# Changelog

All notable changes to Conch are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/). A tag with a pre-release suffix
(`v0.1.0-alpha.1`) is published as a GitHub pre-release; a plain tag is a draft
release that Nick publishes.

## [Unreleased]

## [0.1.0-alpha.34] - 2026-12-27

This pre-release is about who can do what on a server, and about a calmer look. The permissions page shows what a change would do before you save it, and every agent has a person who answers for it and can never do more than that person. The browser and the desktop app have quieter controls, and Linux screen shares carry the sound of all your apps but leave out Conch and Discord.

**In short:**
1. Back up.
2. Upgrade the server and the desktop apps together.
3. With voice: upgrade LiveKit by hand.
4. With agents: run `conch admin agents list`.
5. With operators who are not owners: look through their credentials.

Without agents or extra operators, you can skip the notes on them.

**Back up each server before upgrading from alpha.33.** Migrations 78–93 apply automatically at startup. An older `conchd` refuses the upgraded database, so going back needs the pre-upgrade backup, and anything written after the upgrade is lost. See [Upgrade and rollback](docs/deploy.md#11-upgrading-and-rolling-back). Six of the migrations also record something about what you already have: how each member got into a channel, as far as the audit log can show (80); a sponsor for each agent (82 and 87); "no cap" as the lifetime number of channels, so nobody is refused one (84); a profile name for the permissions your members have now (86); and temporary voice rooms off where a role has no voice (92). A server that never changed its permissions gets the profile name "custom", because its members may create private channels. If you skipped [alpha.33.3](#010-alpha333---2026-12-25), its fix is in this release too.

**If your server has voice, upgrade LiveKit to 1.14.1 as well** (#3412). In older versions, a person in a call could crash LiveKit and end every call on the server. `conch-server upgrade` doesn't touch LiveKit, so follow [Upgrading LiveKit](docs/deploy.md#upgrading-livekit). The restart stops calls for up to about half a minute, on every Conch instance that uses this LiveKit. After the restart, reload every Conch page and restart the desktop app, then join voice again: a page from before the upgrade may show you in voice while nobody hears you. We tested 1.14.1 on one machine only, so finish with the guide's check: two people in a voice channel, one of them on a mobile network.

**If you have agents,** each one now has a sponsor, an operator or owner who answers for it. `conch admin agents list` shows who.
- **Who gets which agent.** The last operator who wrote its manifest, if that person is still an operator. An AI administrator, and any agent without such a person, gets the owner with the lowest id. An agent that already had more access than its operator is moved to that owner too, and the owners get a notice. No access is taken away, except on a server with no enabled owner: there, an agent without a sponsor is refused everything until an owner gives it one, and an agent with more access than its sponsor loses the extra part.
- **An agent the upgrade moved** keeps its old credentials and hooks. The audit log shows `agent_sponsor_reassigned` with `reason=upgrade_over_ceiling`. Check them with `conch admin credential list <agent-id>` and `conch admin hook list`, and revoke the ones that shouldn't stay.
- **To move an agent yourself,** an owner runs `conch admin agents sponsor <agent> <person>`. That ends its credentials and hooks: issue a new credential with `conch admin credential issue <agent-id> --label <label>`, and make its hooks again. A token given with the old `--mcp-token` flag isn't ended; remove it on the host and restart `conchd`.
- **Disabling, hiding or demoting an operator now disables the agents they sponsor** and revokes those agents' credentials. Enabling the operator again doesn't bring them back: an owner enables each agent, and it needs a new credential. To keep them running, move them first.
- **Only an owner or the sponsor can give an agent more access.** Other operators can only take away. A sponsor who is not an owner needs an approval, and is refused until an owner names a channel for those approvals with `conch admin agents scope-channel <channel-id>`. Everyone who can decide approvals in that channel must be allowed to manage members, so make a private channel with only your operators and owners in it.

**If you have operators who are not owners, look through their credentials once** (#3415). Conch now records which credential another one was made with, but can't know it for older ones. An old credential, hook or sign-in link that was made with somebody else's credential keeps working. Such a credential can still approve that person's own request until you revoke it, and it is missing when you list or end what that person issued. So where somebody else once made a credential for an operator, revoke the ones that operator made or rotated afterwards, unless you know they used a sign-in of their own, and issue new ones. [Upgrading an existing instance](docs/manual.md#upgrading-an-existing-instance) says how to find them.

**The presets do more than before.** Applying **group** now turns off private channels for members and sets a lifetime cap of 10 channels each; **personal** sets the cap to 0. On a new server, **Open** sets what group sets, and **Restricted** what personal sets. An existing server changes only when someone applies one.

**Settings for the host, all optional.** `--channels-per-member` (`CONCHD_CHANNELS_PER_MEMBER`) is a ceiling on the channels one member may ever create. `--invite-allowance` (`CONCHD_INVITE_ALLOWANCE`) is now a ceiling the owner can lower, and accepts `0` for "nobody". `--passkey-rp-id` (`CONCHD_PASSKEY_RP_ID`) turns passkey registration on, and `CONCHD_PASSKEY_ORIGIN` only works together with it; leave both unset for now. `conchd` does not start with `--bots-hosted-private` or `CONCHD_PASSKEY_RELATED_ORIGINS`: neither is supported yet. No flag or variable was removed.

**Look at the server addresses in your settings before you upgrade** (#3464). Conch is now built with a newer Go, which refuses malformed addresses that used to work, such as `http://::1:8080` or `http://[127.0.0.1]:8080`; write `http://[::1]:8080` and `http://127.0.0.1:8080`. `conchd` doesn't start with such an address for LiveKit or for the translation provider. With one for ntfy it starts and sends no notifications, and the log says `ntfy disabled by invalid configuration`.

**If you have scripts that use the API or `conch admin`,** check three things. Wire changes are additions only: no schema version changed.
- Writing an agent's manifest can answer `202` with a request waiting for approval, and then nothing has changed yet.
- Turning voice off for a role also needs `create_temporary_rooms` off, which operators have on by default. Send both in one API request, or run `conch admin permissions set --operators off create_temporary_rooms` first.
- On a server with the Private profile, which an upgraded server with the old Personal settings gets too, an owner or operator who adds themselves to a private channel they don't manage is refused with `409 operator_join_needs_confirmation`. Send `confirm_operator_standing: true`, or add `--confirm` to `conch admin member add`.

**Upgrade the desktop app with the server,** and reload open browser tabs. A packaged desktop accepts only the server release it was built for. On Linux, read the sound entry under Changed before you share your screen: more is heard than before.

**Not switched on yet:** signing in with a passkey, temporary voice rooms, agents in voice calls, and several communities on one `conchd`. The Android app does not ring for a private call yet (#3339).

### Added
- **The permissions page shows what a change will do before you save it** (#3250, #3254, #3257). In **Settings → Roles and permissions**, each row is an action in words, with columns for members, operators and agents. A change first shows who would lose what, which links would stop and which calls would end, and only then can you save it. The buttons that turn off one person's voice or invites show the same. On the command line, add `--dry-run` to `conch admin permissions` and to the invite and voice switches. The members panel also marks people who can approve because they created the channel.
- **Ask who can do something, and why** (#3251, #3252, #3255, #3273). Pick a person or agent and an action, and Conch answers yes or no with each reason. Members can ask **Why?** about anything they can't do themselves; asking about someone else needs `manage_members` and `manage_channels`. The command line has `conch why` and `conch admin why`. Administrators can also preview the server as an agent sees it, read-only.
- **A requests inbox and a permission history in Settings** (#3253, #3256, #3272). Operators see open member link, agent access and account recovery requests in one list. People who may read the audit log get a page with permission changes only, newest first (`conch admin audit permissions`), and an AI administrator with that permission can read it too. Reading it is recorded in the audit log.
- **Member profiles: Private, Community and Workplace** (#3159). A profile sets what members may do, and how many channels each may create, in one step. Private: members talk, share and use their camera, but don't create channels or invite. Community: members create public channels and invite, up to 10 channels each. Workplace: members create public and private channels, up to 25 each, and admins invite. Choose one on the permissions page or with `conch admin permissions profile <name>`; operators' permissions never change.
- **Server limits an owner can lower** (#3156, #3157). The permissions page lists open member links per person, member links per hour, channels per day and the new lifetime number of channels per member, each with its default and the host's ceiling. The lifetime number counts archived and deleted channels too. It is 10 on a server first started with this release, and there is none on an upgraded one until an owner sets it. The command is `conch admin permissions limits set <limit> <n>`.
- **Every agent has a sponsor and never holds more than that person** (#3148, #3149, #3150, #3151, #3416). The sponsor is an operator or owner. An agent's access to a channel works only while its sponsor is a member who was invited, joined, made the channel, or was added by one of its own managers. Being added by an operator or owner who doesn't manage the channel doesn't count, and that includes `conch admin member add` in a channel made with `conch admin channel create`. Its other permissions work only while the sponsor has them. Anything above that is paused, with a notice, and comes back when the sponsor regains it. An owner sponsor has no such limit. A sponsor who is not an owner adds access through an approval that neither they nor the person asking may decide, unless they are an owner; once approved, `conch admin agents apply` writes it. Moving an agent to another sponsor ends its credentials and hooks, closes the invite links it made and drops its connections, so whoever ran it for the old sponsor loses that access. An old sponsor who is still an operator with `act_as_members` can issue it a new credential, which the audit log shows. The audit log names the sponsor on everything an agent does.
- **Agents can create, join and look up channels like a member** (#3152). Three new abilities, off until you give them, each within the sponsor's own rights: make a channel of its own, list and join public channels, and read the member directory. An agent and its sponsor count toward one lifetime channel cap.
- **Channel managers are told when an operator uses their rank in a private channel** (#3158, #3160, #3208, #3220). If an operator, an owner or an AI administrator adds themselves or someone else to a private channel they don't manage, or makes someone a manager there, the channel's managers get a notice saying who, whom and when. The same goes for someone who joins through such a person's link. On a server with the Private profile, operators must confirm before they add themselves. Making the channel public first no longer avoids either.
- **See how each member got into a channel** (#3147). `conch channels members <channel>` lists the members. Channel managers, and people who may manage all channels, also see how each one came in: invited, joined, added, or added by an operator's rank.
- **Search inside a direct message** (#2024). **Search this conversation** finds messages that contain every word you type, newest first. Only the two people in the conversation can search it. Channel search never shows direct messages.
- **The desktop app asks before a server switch ends your call** (#2726). If you are in voice, in a private call or sharing your screen, switching servers, opening an invite to another server or clicking its notification asks first. **Stay here** is the default.
- **For people who write bots: a server bot can read and answer** (#2925, #2926, #3189). You give an agent a bot profile that says which model and provider it uses. The bot then sees only messages meant for it (a mention, a reply in its thread, a whisper), can read some earlier messages for context, and answers once each. Channel managers decide whether a channel answers to bots at all, and the channel shows a line when a bot joins or its details change. This is an API: Conch ships no ready-made bot, there are no settings pages for it, and bots whose provider is hosted elsewhere get nothing yet. See [Server bots](docs/manual.md#server-bots-bot-profiles).
- **The server sends a push wake when a private call rings** (#2867). If the server has push turned on (it is off by default), it goes to the called person's own devices with notifications on, says nothing about the call, and is sent again when the ringing stops. This is the server half only: the Android app does not ring for it yet (#3339).
- **Passkeys, server side only** (#3084). Off by default. A host can turn on registration with `CONCHD_PASSKEY_RP_ID`, and people can then add, rename and remove passkeys through the API. No client has a page for it, and a passkey can't sign anyone in yet. See [Passkeys](docs/deploy.md#passkeys).
- **A test agent for automated tests** (#3153). `conchd agent fixture` makes, on the host only, an agent that can read and post in the channels you name and nothing else.
- **A thirteenth permission, "Start temporary voice rooms"** (#3230). It is listed on the permissions page, off for members and on for operators, but nothing uses it yet. Choosing the Community or Workplace profile by name turns it on for members.

### Changed
- **Calmer controls and shorter voice bars** (#3185, #3363, #3366). In the browser and the desktop app, buttons in the top bar, channel list and member rows are plain text until you point at them. In voice, the bar is one row of icons with tooltips, and the talk key and voice diagnostics moved into **Voice options**. Out of voice, the bar is one row too: **Join voice**, **Watch only** and **Voice options**, where the microphone test and choice now are.
- **Your profile at the bottom left** (#3368). In the browser and the desktop app, your avatar, name, server and the **Settings** button sit at the bottom of the left sidebar. A dot on your avatar shows the connection, and any problem is written out. The phone layout is unchanged.
- **Linux screen-share sound carries all your apps, not just one** (#3184). A share used to lock onto the first app that made a sound, so a notification could keep a video's sound out. Now it follows all apps as they start and stop, and still leaves out Conch, Discord and other call apps it recognises. **Change** narrows it to one app. Notifications and other apps' sounds reach viewers too, and so does a call in a browser tab or in an app Conch doesn't recognise, so narrow the share if you don't want that. If you ever picked an app under **Sound from**, your shares carry only that app until you choose **All apps (except the call)**.
- **Operators with an authenticator stay signed in in the browser** (#3170). On a server where operators sign in like members, signing in with a code now lasts across visits, as signing in without one already did. On such a server nobody is asked for a password or code again before administration or approvals, so whoever gets hold of an operator's browser sign-in controls the server. A server set to `CONCHD_OPERATOR_TOTP=required` still signs them in for the tab only.
- **A slimmer message box** (#3364). In channels, the message box is one bar at every width. Who the message goes to is a **To:** choice inside it, and the formatting buttons open with **Aa**. Sending, drafts and shortcuts work as before.
- **The people in voice are listed once, under their channel** (#3365). In the browser and the desktop app they have their avatars there, with a ring around someone who is speaking or sending, and the voice bar no longer repeats their names. In the browser, the bar says how many are in voice while you are in a call, and a click on a name in the list lets you change that person's volume or, if you moderate the channel, remove them from voice. The desktop app has neither the count nor this menu. On a phone, the Voice view keeps its own list.

### Fixed
- **Shared sound no longer cuts out on a busy computer** (#3314). When the desktop app fell behind, it threw away up to 160 ms of sound and viewers heard gaps. It now keeps what it has and catches up in small steps.
- **People hear you again after the voice server restarts** (#3565). In the browser, voice could come back showing "Open mic: sending" or "Sending" while nobody heard you, until you left voice and joined again. Muting and unmuting didn't help. In rare cases you may still have to join again.
- **In the desktop app, a lost microphone comes back by itself** (#3355, #3419). If the microphone gave no sound after joining, or vanished during a call, the app stayed on "no microphone" until you left and joined again. It now tries again after 1, 2, 4 and 8 seconds, then every 10 seconds for as long as the call lasts. On Linux there was a second cause: when PipeWire restarted, or Conch lost its connection to it, your microphone was gone and you also heard nobody until you rejoined. Now both come back, normally within about ten seconds of PipeWire running again. Your mute and your choice of devices stay as they were. The terminal's voice helper, `conch-voice`, does the same.
- **Looking up a private call no longer waits for other writes to the database** (#2917). The live connection that carries a person's calls and direct messages now also has a limit on how often one sign-in can reconnect: 30 at once, then one every 2 seconds.
- **On a phone, the Settings header stays on top while you scroll the permissions page** (#3267).
- **A server you remove leaves the desktop app's list** (#2467). If you were signed in to it, it could stay in the list until the app reloaded.
- **The page no longer goes blank in a burst of messages** (#3105). When more than about 50 messages arrived faster than the web client could draw them, for example from a bot, the whole page could turn blank until you reloaded it.
- **On Linux, shared sound starts at the first try** (#3404). In our tests, the sound of a screen share sometimes started about a second and a half late.
- **Unread badges are right after a burst over several channels** (#3422). When several channels got messages at nearly the same time, the web client often updated the badge of only one of them. The others kept an old count, or showed none, until the next message there.
- **Conch tells you when your screen share has no picture** (#3448). If no picture has come from your screen after five seconds, you see "Screen capture is not delivering frames." and can choose **Restart share**. Before, it only said that you were sharing, while the others saw nothing. This works in the desktop app, Chrome and Edge. Firefox and Safari get no such warning, because they don't tell Conch whether pictures arrive.
- **The desktop app says when removing the server you're signed in to fails** (#3444). Removing that server opens the server list before the removal finishes. If the removal then failed, the server stayed in the list with no word why. The list now says it could not be removed, and to try again. The list also follows a removal as soon as it ends, instead of up to 2 seconds later.
- **The Android app gets along with newer servers, and a missed call no longer hides your other notifications** (#3798). When a server sent something the app didn't know yet, the app threw away the whole answer. With an alpha.34 server, for example, an older app shows operators and channel managers "Unknown person" in a voice room. After a missed call, the phone showed only "New activity on" and the server's name instead of a notification for each message, until you read that conversation or a day had passed. The app now ignores what it doesn't know. Apps that are already installed need this update.
- **A picture or a reaction no longer stops a channel from following new messages** (#3809). When you are at the newest message you stay there as pictures load, reactions appear or a message is edited, and a channel that ends in pictures opens at its newest message.
- **A channel you open while the server is away loads by itself once the server is back** (#3810). So does the page itself: it says that it cannot reach the server and tries again, where it used to show the sign-in form. One failed request for older messages no longer leaves "Reconnecting" on show.
- **What you type while the connection breaks for a moment is no longer lost** (#3811). In a channel and in a thread, the box stays open and keeps the cursor. Sending waits until the server is back: Enter keeps your text and says that it is not sent yet.
- **Reading a direct message now clears its alert** (#3812). The bell no longer keeps counting a message you read, here or on another device.
- **Full screen works in the desktop app** (#3661). A watched stream fills the screen; before, the button did nothing. In the app and in the browser there is now a **Leave full screen** button on the picture, beside Escape.
- **After the server's LiveKit restarts, the others hear you again** (#3565). The browser came back into the voice channel and looked connected, but often sent no sound until you joined again.
- **In a private call you hear the other person in full** (#3821). Somebody you had turned down, or muted for yourself, in a voice channel could leave your next private call silent or quiet, whoever it was with.

### Security
- **Old invites no longer open private channels their maker doesn't manage** (#3213). An invite of the kind used before member links could still let people into any private channel its maker was in. Now its maker must manage that channel, or hold `manage_channels`, when the invite is used. An invite with no channel left is invalid; make a new link.
- **An administrative request can't say two things at once** (#3201). A request from an AI administrator with the same key written in two ways, such as `Value` and `value`, showed the person deciding both values while only the last one applied. Such a request is now refused and never reaches an approval.
- **LiveKit 1.14.1 for servers with voice** (#3412). It fixes several ways for a person in a call to crash LiveKit and end every call on the server. A running server keeps its old LiveKit until you change it by hand; see the upgrade note above.
- **A credential made with somebody else's credential now counts as theirs too** (#3415). Unless they are an owner, nobody may approve their own request with a sign-in they made for a colleague. Conch only remembered who made a credential last, so one made in two steps could pass for the colleague's own. Now everyone behind a credential counts, however many steps back: for approvals, for how a channel membership is recorded, for what an agent's credential may do, and for what is listed and revoked when you disable somebody and end what they issued. One gap is left there: some sign-ins of members that came from a sign-in link are not found yet (#3434). Your own sign-ins and the credentials an owner makes work as before. Older credentials don't have this record; see the upgrade note above.
- **Conch is now built with Go 1.26.12** (#3464). Earlier versions were built with Go 1.25.0, whose standard library has known security faults, some of them in code that `conchd` and `conch` use. Hosts should upgrade `conchd`, and people who use `conch` should update it. The newer Go also refuses malformed server addresses; see the upgrade note above. If you signed in to `conch` with one, sign in again with the correct address. Sign-ins saved under any other address keep working.

### Linux desktop app
- **Experimental.** The x86_64 `.deb` is a technical preview pending real-device acceptance ([#1603](https://github.com/njdaniel/conch/issues/1603)). It targets Pop!_OS 24.04 with COSMIC on Wayland and Ubuntu 24.04 with GNOME.
- **Verified on.** Nothing is recorded for this release's package yet. The last recorded run is of the alpha.33 candidates, by Nick, against an alpha.32 server ([#3173](https://github.com/njdaniel/conch/issues/3173)). They passed the [real-device check](docs/release/real-device-check.md), which covers push-to-talk, a window share with sound, echo, mute and deafen. The window share was checked on 2026-12-21 on his Pop!_OS COSMIC machine, with the app unpacked and running through XWayland; the other items on 2026-12-19. Share sound, microphone recovery and the warnings during a share have changed since.
- **Not supported.** X11 screen sharing. ARM64 packages, AppImage, Flatpak and RPM are not offered.
- **Not tried.** On a real computer: this release's new share sound with several apps, the microphone coming back after it is unplugged, voice coming back both ways after PipeWire restarts (so far tried with a small test program, not in a call), share sound after such a restart, the warning about a share without a picture, and the question before a server switch. Also the package's install and upgrade, tray, notifications, lock and suspend, saved sign-ins, and Ubuntu with GNOME.
- **Known issues.** A call open in a browser tab, Conch's own web page included, a call app that Conch doesn't recognise, or call sound passed on by another audio program can go out with a share. In a Conch call, people may then hear themselves ([#1999](https://github.com/njdaniel/conch/issues/1999)). Now that a share carries all apps by default, this can happen without choosing anything; narrow the share to one app to avoid it. Conch can lose its connection to PipeWire although PipeWire is still running, and your microphone then drops out for a second or two ([#3419](https://github.com/njdaniel/conch/issues/3419)). A share whose picture freezes later on may still show no warning ([#3451](https://github.com/njdaniel/conch/issues/3451)).
- **Verify the download.** Run `sha256sum -c --ignore-missing checksums.txt` and look for `conch-desktop_0.1.0.alpha.34_amd64.deb: OK`. Then verify the attestation for `v0.1.0-alpha.34` using the [Linux desktop tester guide](docs/desktop/linux.md#verify-the-download).

### Known issues
- **Private calls** (#3822, #3823, #3824). If your microphone is unplugged, the call doesn't say so. If the other side loses the network, "Call in progress" can stay for about 40 seconds. Calls play on the system's default speakers, not on the ones you chose for voice.
- **In the desktop app, you still hear somebody you blocked in a voice channel** (#3576). In the browser you don't.
- **Firefox can join a call and hear nothing** (#3501), on a computer with several network addresses, such as with a VPN. This is a fault in LiveKit 1.14, and we haven't seen it with Conch. Joining again can help. The upgrade to 1.14.1 is still right: it closes security holes.
- **Posting gets slow, and can fail, with about 200 people connected at once** (#3801).
- **A channel that was just added or renamed can be missing from your list, or keep its old name, until you reload** (#3734). It happens when the change comes while the page is changing channel.
- **An older Android app shows operators and channel managers as "Unknown person" in a voice room** (#3798). Update the app.

## [0.1.0-alpha.33.3] - 2026-12-25

A hotfix on top of alpha.33: channel names typed with a space at the end (as phone keyboards add) were refused. Upgrade the server and the desktop app together: a release desktop build signs in only to the server version it was built with, so an alpha.33 desktop app refuses an alpha.33.3 server until it is upgraded to the alpha.33.3 build. The browser app comes with the server.

There are no alpha.33.1 or alpha.33.2 releases: both tags were made, but nothing was published. alpha.33.1's Android build refused a hotfix version number, so the Android version code was widened to hold one (#3378). alpha.33.2's release evidence check accepted only main's CI, which a hotfix commit never has, so a hotfix's evidence is now a manual CI run on its protected release branch (#3388). alpha.33.3 is the same fix with both changes.

### Fixed
- **Channel names with a space at the start or end are accepted again** (#3361). A name typed with a trailing space (phone keyboards add one after a word) was refused with "it needs a letter you can see". The server now removes spaces at either end of a channel name when the channel is made or renamed, and the web forms for a new channel, a channel rename, a name change and sign-up do the same before sending. Spaces inside the name are kept.
- Hotfix releases can pass the release evidence check again: a hotfix tag's evidence is a manual CI run on its protected release branch at the tagged commit (#3388).

## [0.1.0-alpha.33] - 2026-12-19

This pre-release changes how operators sign in and adds more for people who use several servers. Unless the host requires an authenticator, operators now sign in and stay signed in like members do, and two-factor becomes each operator's own choice (ADR-012 amendment, #3093). The desktop app badges your other saved servers, notifies you about them and has one inbox across them, the web client lists your other servers in Settings, and members can ask for a member link. Incoming hooks accept Discord- and Slack-shaped posts. The desktop app is stricter about revoking sign-ins it will no longer keep, and a round of phone and screen-share layout fixes follows the second UI pass.

**Set `CONCHD_OPERATOR_TOTP=required` before upgrading if your operators must still use an authenticator.** A missing or empty `CONCHD_OPERATOR_TOTP` now means `optional` on every server (#3093, the ADR-012 amendment); it used to mean `required` on a normal server. Add the line to the server's environment file before you upgrade. A `required` server keeps the old sign-in rules (an authenticator at every operator sign-in, proof before administration, no removal of two-factor), with the unlock changes of #3100 below.

**What `optional` means now.** An operator signs in as a member does: with a password, plus the authenticator code only if they have set one up. The sign-in is the member's renewable one. Nobody, operator or member, is asked for a password or code again before administration or approval decisions. Two-factor is each operator's choice, set up or removed in Settings, so an operator with no authenticator controls the server with a password alone. The desktop app keeps an operator's sign-in. The browser keeps it only for an operator with no authenticator; one who has an authenticator is signed in for the tab only (#3170). `CONCHD_OPERATOR_KEEP_SIGNIN=off` no longer stops these sign-ins being kept. A temporary server (`CONCHD_MODE=temporary`) and a server already set to `optional` get the same new rules; `required` with `CONCHD_MODE=temporary` still stops `conchd`. `/healthz` now tells anyone `operators_as_members: true` on a server that is not `required`, and `conchd` logs a warning at every start while the setting is `optional`.

**After upgrading without `required`, check who can now sign in.** The upgrade revokes no sign-in. On a server that was `required` until now, the first start after it logs `operators_password_only`, the number of operators who have a password and no authenticator and can now sign in with the password alone. Later starts do not repeat it; the `server_mode` audit event keeps it. Demote or disable any you do not expect. `conchd operator recover` does not close this on an `optional` server: it leaves the account's password in place (#3175).

**Back up each server before upgrading from alpha.32.** Migrations 75–77 apply automatically at startup: they add member link requests (#2949), the format of an incoming hook (#3036) and when an unlock was made (#3100).

**Promotion ends a member's renewable sign-ins.** Making a member an operator or owner now revokes their renewable sign-ins (from a password, an invite, a sign-in link or a device link) in the same step (#3025); they sign in again. This covers promotions made from alpha.33 on. On a server that stays `required`, sign-ins of a member promoted before the upgrade are not swept: use **Sign out everywhere** on each operator promoted before alpha.33 (#3051).

**Upgrade the desktop app with the server.** A packaged desktop accepts only the server release it was built for. This is the first release the alpha.32 desktop app can tell you about: it shows "Conch X is available" and opens the release page, and you still download and verify the file by hand.

### Added
- **Members can ask for a member link** (#2949). When an operator names a link-request channel, a member who may not make member links asks for one (`POST /v2/invites/requests`, `conch invites request`, or the **Invite someone** panel). Someone holding `manage_members`, never the requester, approves it in that channel; the requester then claims the link once (at most 5 uses, at most 7 days). The link works only while its approver still holds `manage_members`, and the code is shown only to the requester.
- **`update-prepare`, the keyless first step of a desktop update promotion** (#2974). `go run ./scripts/update-prepare TAG CHANNEL --out DIR` downloads a release's `checksums.txt`, `release-evidence.json` and `update-manifest.json`, verifies each attestation pinned to `release.yml` and the tag's ref, checks the files against `checksums.txt` and the release evidence (base record, candidate digest, first run attempt, every CI gate passing), refuses drafts, mutable releases, tags outside the channel and tags not newer than the live signed feed, and writes the unsigned bundle with preview feeds and `summary.txt` for `update-sign`. It holds no key.
- **`update-sign`, the offline signer for desktop update feeds** (#2975). It signs a release into a channel from the attested release files, its own ledger and its own clock, never from what a bundle supplies. It shows the tag, every asset's SHA-256 and size and the SHA-256 of `checksums.txt` before it asks for a passphrase. It also makes and proves feed keys (`keygen`, `prove`) and re-signs unchanged feeds (`--refresh`). Nothing is signed for installed apps yet: the key ceremony (#2979) comes first.
- **Daily alerts warn maintainers before update metadata expires** (#2977). The watch checks the desktop update feeds and APT repository metadata and posts an alert to the tracking issue when either is nearing expiry.
- **`update-publish` and attested update manifests, for maintainers** (#2973, #2976, #3028, #3030). A release now writes and attests `update-manifest.json` from the desktop builds, and `update-publish` verifies signed desktop update feeds and deploys them atomically to Cloudflare Pages. Nothing is signed for installed apps yet; this is the release machinery behind the update-notice work.
- **Incoming hooks accept Discord- and Slack-shaped posts** (#3036, #3064). A hook has a `format` (`conch`, the default and every existing hook, `discord` or `slack`), set once when it is created with `POST /v1/hooks`; tools such as Grafana, Alertmanager and CI jobs can then post to its URL as they would to a Discord or Slack webhook. A known subset of each vendor's body is read (Discord `content` and embeds; Slack `text`, `header`, `section`, `context` and `divider` blocks, legacy attachments and form-encoded `payload=`), and `username` and avatar overrides are never applied: the author is always the hook's principal. Migration 76 adds the column. A Discord- or Slack-shaped body sent to a `conch` hook now gets `hook_format_mismatch` instead of `invalid_request`. See `docs/user/incoming-webhooks.md`.
- **"Your servers" in the browser's Settings** (#3038, #3066). A list of other Conch servers you use, each a plain link to that server's `/app/`, kept only in this browser (add an address, or **Copy list** on one server and paste it on another). Only this server's row shows an unread count, nothing is sent anywhere, and **Forget the list** clears it. Anyone using the browser profile can read the list.
- **The desktop rail badges your other saved servers** (#2727, #3040, #3041, #3077). Each saved member server that is not the active one shows an unread dot and a count of decisions waiting, checked in the background about every minute (every five while the window is hidden). **Check my other servers for new messages** in Settings turns it off. On a server set to `required`, operator sign-ins are never polled, so a server you are signed in to as an operator shows no badge there.
- **Desktop notifications and one inbox across every saved server** (#3037, #3080). When another saved server goes from no unread to unread, or its waiting decisions rise, the desktop app shows one notification, titled with the server's saved name, at most once a minute per server; clicking it switches to that server. An **Inbox** button on the rail lists them all. **Notify me about my other servers** in Settings is on by default and applies only while checking other servers is on.
- **Operators stay signed in on the desktop app** (#3128). On a server not set to `required`, an operator's own password sign-in, or the code step that completes it, is kept in the system keyring like a member's, and the app asks the server again at each sign-in and each start. On a `required` server, an operator's sign-in still lasts only in its window unless they tick **Keep me signed in on this computer** on the code step.
- **Turn two-factor on or off in Settings** (#3139). On a server not set to `required`, an operator can set up an authenticator, with the key shown only after **Reveal the key**, or remove it with their password and a current code, all from Settings. A `required` server never offers removal.

### Changed
- **"Who can invite" says who may make member links, in the CLI and the web client** (#2953, #2988). `conch admin join status` and `conch admin join set` print the same sentence the web shows while the address admits no one, naming "owners only", "operators only" or "members and operators" from the `make_member_links` permission. If the permissions document cannot be read (a caller without the right, or an older server), the previous warning shows instead.
- **`conchd` keeps up to 96 SQLite connections warm for a minute** (#3043, #3056). A burst of concurrent signed-in requests opened a fresh connection for almost each one; in the maintainers' measurement a 96-request burst went from a median 206 ms to 8 ms. The cost is about 40 MiB of memory while the pool is warm, released a minute after traffic stops.
- **Operators sign in like members** (#3093). On a server that does not set `CONCHD_OPERATOR_TOTP=required`, an operator signs in and stays signed in as a member does, two-factor is each operator's choice (set up or removed in Settings), and nobody is asked to re-authenticate before administration or approval decisions. An empty `CONCHD_OPERATOR_TOTP` now means `optional` on every server: to keep the old rules, add `CONCHD_OPERATOR_TOTP=required` to the server's environment file before upgrading. After upgrading, check the `operators_password_only` count in the log of `conchd`'s first start: it is how many operators can now sign in with a password alone. Demote or disable any you do not expect; see the upgrade notes.
- **On a server set to `required`, an unlock now lasts while you use it, up to 30 minutes, and kept operator sign-ins ask for it more often** (#3100). A proof of your password and code still stands for 10 minutes, but each successful action that needs it moves the end to 10 minutes after that action, up to 30 minutes after you proved yourself. Viewing pages, `whoami` and refused requests don't extend it, and changing your password, signing out everywhere, a role change, an operator-policy switch or a restore still ends it at once. On a kept desktop or Android operator sign-in, every member link (limited ones included) and an owner's audit export now need that proof; ordinary operator sessions are unchanged. Approval decisions made from a kept sign-in record in the audit log when the proof they were decided under was made. On other servers nothing asks for this proof before administration or approvals (#3093).
- **Share quality defaults to 1080p at 30 fps, and viewers see what they receive** (#3127, #3138). A saved choice still wins, and the desktop companion keeps Source at 60. A watched share shows only "Receiving 1280×720 · 16 fps"; the sharer still sees what they requested. The "Get the desktop app" banner stays when you join voice (it gives way only while you watch a share) so the page does not jump, and the phone top bar reads name, host, Connected, with "In voice" as a pill on the right.

### Fixed
- **Conch tells you when to restart for your Linux keyring** (#2991). If Conch skips a saved sign-in because it started without an unlocked keyring, it offers **Quit Conch** so you can unlock the keyring and reopen the app.
- **The desktop app is more careful with saved sign-ins** (#2990, #2992, #2993, #2996, #3002, #3023, #3096, #2995, #2997, #2999, #3000, #3020, #3094, #3118). A sign-in during a keyring outage no longer deletes a valid saved sign-in; a replaced saved sign-in is revoked at the server; signing out of a saved sign-in the app cannot read no longer drops it silently; restore keeps retrying after an "unsupported version" answer; and a write that was cut off never deletes an unread saved sign-in. When a sign-in cannot be revoked at the server, the app now says so.
- **Phone message rows are compact, and direct messages show your name** (#3126, #3129). Every row on a phone has one short header, with a 44-pixel touch area kept. Your own direct messages show your name and picture instead of "You", an unread conversation is bold with the same unread pill as channels, and the direct-message header has the channel header's padding and divider.
- **Settings warns when you have no recovery codes left** (#3125, #3130). With none left, Settings says so and offers to make new ones; with one or two left the count is marked as a caution. Your current sign-in is labelled "This device" with **Sign out here**, **Profile picture** moved to the top of Settings, and the desktop keep-signed-in note no longer says an authenticator is required.
- **Editing your newest message no longer shows a false "Jump to latest"** (#3123, #3132). The editor, with Save and Cancel, scrolls into view and stays there as it grows. The thread reply box gets the composer's formatting toolbar and emoji picker (attachments are not offered in threads), and the thread jump cue has room under the log.
- **Your own voice chip says whether you are talking or muted** (#3124, #3133). It reads "you · talking", "you · muted" or "you · deafened" like everyone else's, with a small red dot for mute, and **Unmute** is neutral instead of green. The phone strip's talk button reads "Talk" ("Talking" while held) instead of a clipped "Hold to talk".
- **A screen share no longer pushes the voice controls off screen** (#3122, #3135). In the desktop app (windows 800 pixels or taller) and on phones the stage shrinks first, so the strip, Voice options and Leave voice stay in the window, and phone Chat while watching keeps the title row under the player and banners below the composer. On the phone Voice view while watching, Leave voice can still start under the nav until you scroll.
- **An operator's password sign-in in the browser now lasts like a member's** (#3161). On a server where operators sign in like members, it is kept across visits and no longer stops at the "operator credential" warning. An operator who has an authenticator is still signed in for the tab only (#3170).
- **Linux share sound never carries a call app.** A share no longer captures Discord's or another WebRTC call client's audio, or Conch's own, even if picked; the share follows the chosen app as its streams come and go (#3179).

### Security
- **The desktop app revokes sign-ins it will no longer keep** (#3012, #3019, #3047, #3055, #3046, #3054, #3108, #3111, #3112, #3113, #3115, #3117, #3033, #3070). Sign-ins kept nowhere end at the server when the app quits; removing a profile does the same once `/healthz` confirms the server's version, and switching away from a guest's profile ends the guest's sign-in. Races between switching, removing and signing out no longer leave a sign-in alive, and a lock hook that throws can no longer skip the lock's mute and share end (#3095, #3119).
- **Promoting a member to operator or owner ends their renewable sign-ins** (#3025, #3049). The server revokes them (sign-ins from a password, an invite, a sign-in link or a device link) in the same transaction as the role change, audits each as `promoted_single_factor_sign_in` and closes their sockets. The promoted person signs in again; the promoting admin's own sign-in is untouched, and demotion is unchanged.

## [0.1.0-alpha.32] - 2026-12-15

This pre-release finishes the second wave of UI-audit fixes and adds features for phones and the desktop app: Android notifications through UnifiedPush and ntfy, with no Google services; a notification for a missed private call; the desktop app tells you when a newer release is out, and lets you switch servers from a left rail; a keyboard shortcut sheet; a live preview of your own screen share; and chat translation through a self-hosted provider, off by default. It also tightens security around kept sign-ins, phones and approvals, and `conch-adapter` no longer runs Claude Code with its permissions skipped by default.

**Back up each server before upgrading from alpha.31.** Migrations 72–74 apply automatically at startup: they add the chat translation tables (#2836), a read time for direct-message read marks, used by missed calls (#2240), and the client kind of a kept sign-in (#2856).

**Upgrade the desktop app with the server.** A packaged desktop accepts only the server release it was built for. **This is the last desktop release you have to find by hand:** from alpha.32 on, the desktop app tells you when a newer release is published (#2905); the first such notice appears when alpha.33 is out.

**If you run `conch-adapter` with its default command,** it now gives the model no tools (#2938). To keep a tool-using agent, set `CONCH_ADAPTER_CMD` yourself; the manual explains the risk.


### Added
- **Missed private calls show in Notifications** (#2240, #2881). The browser and desktop app alert the person who missed the call, subject to their notification settings, and the server can send a content-free wake to eligible devices when Web Push is enabled (off by default). Opening the direct message in a focused window marks the missed call read, even in an empty conversation.
- **A new server asks its owner what members can do** (#2676). On the first sign-in, the web client shows the owner the two setup choices, Open and Restricted, with what each turns off (Restricted hides the member directory), and records the answer once. Servers that already existed never see it and keep exactly what they have. The admin panel's Joining section now says **Who can invite**, as a warning when members can bring people in and nobody chose that, and the sign-in page of an invite-only server says "You need an invite link or an account to join."
- **A keyboard shortcut sheet, and F6 to move between areas** (#2721). In the browser and the desktop app, **Ctrl+/** (**⌘/** on macOS) lists every shortcut with your platform's key names and your talk key; **Settings → Keyboard shortcuts** opens the same sheet without a keyboard. **F6** and **Shift+F6** move focus between the channel sidebar, the conversation, the composer, the members panel and the voice area, skipping the ones that are hidden. A talk key set to F6 keeps F6.
- **Switch servers from the desktop app’s left rail** (#2725). The rail marks the active server and offers **Add a server** and **Manage servers**. Expand it to see server names, accounts and sign-in states, plus the active server’s connection state. In narrow windows the rail stays collapsed and the composer’s controls compact to give the message field more room.
- **Get the apps from Settings while signed in** (#2831). In the browser, **Get the apps** appears in the Settings header when the server offers a download page. It opens in a new tab so a call or screen share can carry on.
- **Translate channel messages in the browser and desktop app** (#2836, #2837). Translation is off by default and requires a self-hosted LibreTranslate service configured and enabled by the server operator. Review and accept the service disclosure, then choose **Translate to…** on a message or enable automatic translation in **Settings → Language and translation**, where it is off by default. **Show original** brings back the original text, and spoilers stay hidden in translations.
- **Sharing your screen shows you a small live preview, in the browser and the desktop app** (#2864). The preview plays your own capture, muted, beside the LIVE badge, and sends nothing extra. Hide preview is now remembered: the browser keeps the choice across visits, and the desktop app keeps it until it quits.
- **Android members can get notifications through UnifiedPush** (#2866). Notifications are off by default and require Web Push on the server and a distributor such as ntfy on the phone. Turn them on from **Notifications** in the app to get alerts while it is closed, without Google services. A push wakes the app to check the server, using a member sign-in encrypted with Android Keystore and excluded from backups and device transfers.
- **Android browsers offer the Conch Android app** (#2889). In an Android browser, and in Conch installed from it to the home screen, a banner at the top offers **Download app**, which opens this server's download page. It appears only when the server is a release build, whose page has that release's APK, and not while you are in voice. Dismiss it with **×**; **Settings → Get the apps** stays.
- **The desktop app tells you when a newer release is out** (#2905). It asks GitHub for the list of Conch releases 30 seconds after it starts and about every six hours, and shows "Conch X is available" with a button that opens that release's page on GitHub. It downloads and installs nothing; you still verify and install the file by hand. When your server runs a newer release that is on GitHub, the notice and the paused server's row offer "Get Conch S for this server". It never offers an older release, waits while a call or a screen share is on, sends no account, server or profile, and never reports "up to date" when it could not check. Turn it off in Settings → Desktop app → Check for updates automatically.
- **Invite someone straight into a channel from the web and phone invite panel** (#2910). Opened from a channel's **Invite people**, the panel offers **Also add them to #channel** to anyone who holds `manage_channels` and is in that channel. It is on by default for a private channel. People who use the link join the server and that channel, in place of the default channels. Your links now show which channel each link adds people to. Channel managers and members see the panel as before, with the step to add the person after they join.

### Changed
- **Watched streams show the quality you’re receiving** (#2695, #2710). The player labels the received resolution and frame rate beside the requested quality, wraps the stats when space is tight, and hides the received readout while reconnecting. The stream switcher appears when at least two shares are live, and a lone share still names the sharer in the compact phone player. The share quality menu labels **Resolution** and **Frame rate**, and the phone voice controls label **Help**.
- **Direct messages have a one-row header and clearer message rows** (#2700, #2712). The header keeps Back, the other person’s name and Call on one row, and the first visible author stays below it on a phone. Messages show an avatar, author and time, with Edit and Remove in a keyboard-accessible **⋯** menu. The unread count appears on the conversation row, and the gear in **Direct messages** opens **Who can message me**.
- **Settings puts account controls together** (#2709, #2717). **Account and security** groups the account controls, shows which panels are open, and lets you retry if recovery codes fail to load. **Sign out everywhere** stands apart from **Sign out** and still asks for confirmation. Settings labels your role, puts Appearance labels above their controls, and shows the system-theme hint when **System** is selected.

### Fixed
- **Voice roster updates keep the controls in place** (#2512, #2775). The phone Voice view reserves two rows for its first four people, and tapping a shortened name shows it in full. The sidebar uses a waveform for detected speech, and compact rosters mark speaking, muted and deafened with icons that take up no extra space. In a narrow desktop app window the voice dock also appears outside the Voice view.
- **Voice options keeps the server and connection in view** (#2693, #2825). On desktop, the popover fits between the top bar and the voice dock, scrolls inside that space, and has a **Close** button that returns focus to the toggle. In the desktop app, **Voice diagnostics → Call quality** now says call quality isn’t shown there yet.
- **Phone voice controls are labelled and stay within reach** (#2697, #2774). The compact strip labels **Open mic**, **Mute** and **Leave**, gives Leave extra space, and keeps its height while retrying a failed connection. At 320 pixels wide, switching to open mic with the camera on keeps the strip on one row and the chat composer in view. **Dismiss** on the talk-key warning has a 44-pixel touch target.
- **Agents and people are easier to recognise in the Members panel** (#2703, #2713, #2715). Agents have an outlined badge and a diamond avatar marker in chat, member lists and approval requests, and the Agents panel shows a pending approval or the last post you can see from an agent without a live session. The panel opens at the top with your Approver badge if you have one, and People rows fit on two lines with full names available when shortened. **Community members** starts collapsed and leaves out people already listed in the channel.
- **Phone chat leaves more room for messages** (#2711). The account notice fits on one line with **Details**, only your latest sent message keeps the Sent label, and removed messages have a muted italic placeholder. Reaction chips show which ones are yours, and hover, long-press or the keyboard opens the list of who reacted. A clipped reaction bar leaves **Jump to latest** hidden while its message is in view.
- **Lowering a screen share's quality no longer freezes it for a moment** (#2752). On Linux, changing a live share's frame rate or size restarted the screen capture, and watchers could get no picture for about two seconds. A lower choice is now applied while encoding, so the capture keeps running; raising the quality can still restart it briefly. Firefox keeps the old behaviour.
- **Focused shares stay clear of the phone call controls** (#2769, #2873). At 568×320 in landscape, the call header scrolls with the view so the share’s title, **Stop watching** and playback controls stay reachable. In portrait with large text, a tall header also scrolls with the tiles, and a shorter one stays pinned above the focused tile.

### Security
- **`conch approve`, `conch reject` and the TUI no longer trust an approval's wording** (#2729). An agent could label an option that approves "Deny", or give a refusing option the id "approve". The TUI now shows each option as "Approve: …", "Reject: …" or "Other: …" from what the option does, and `conch approve` / `conch reject` choose the option that approves or refuses, print what you chose, and refuse an `--option` of the other kind. `conch approve --option refuse` no longer works: use `conch reject`.
- **Operators can create limited member links without entering a password or code again** (#2830). The exception covers links that expire within 30 days, allow one to ten uses, use a credential lifetime of at most 90 days, and stay within the server’s allowance for open limited links. Links that add people directly to a channel and other links outside those limits still ask for fresh sign-in proof.
- **Kept operator sign-ins need fresh proof for every approval decision** (#2855). A kept sign-in on desktop or Android needs password and authenticator-code proof from the past 10 minutes to decide an approval. The approval stays pending if the proof is missing or expired.
- **The server can issue kept operator sign-ins for Android clients** (#2856). A client must opt in, the server must allow kept sign-ins, and the operator signs in with a password and authenticator code. The sign-in expires after seven idle days or 14 days in total, whichever comes first. The Android app side, which keeps the sign-in sealed behind the phone's lock, follows in a later release, and this release's Android app doesn't offer operator sign-in yet.
- **Promoting a member to operator ends sign-ins that have held a push registration** (#2875). The server revokes those credentials even if their registrations already ended, and closes sessions and registrations still using them. Before each send attempt it checks whether the registration is still active and drops the wake if it has ended.
- **A phone left unopened now signs out on schedule, even while it shows notifications** (#2876). Each notification made the phone fetch the pending feed, and that fetch renewed its sign-in, so anyone who could message or ring you kept a lost phone signed in. The feed and current-call reads a wake makes no longer count as use; opening the app still does.
- **Your phone browser mutes your microphone when you leave the page** (#2877, #2869). Locking the screen or switching apps mutes an open mic in channel voice and in private calls, even while the call is connecting. Hiding the page also releases a held talk key in private calls. When you come back, choose **Unmute** to use open mic again.
- **The server limits current-call checks per credential** (#2883). `GET /v1/calls/current` allows a burst of 30 requests and replenishes one request every two seconds. When the limit is reached, the server returns HTTP 429 with `Retry-After`.
- **`conch-adapter`'s default command no longer skips Claude Code's permissions** (#2938). The default is now `claude -p {prompt} --model {model} --tools "" --strict-mcp-config --output-format text`: the model gets no built-in tools and loads no MCP servers, so channel text cannot make it read files or run commands. An operator who wants a tool-using agent sets `CONCH_ADAPTER_CMD` deliberately; the manual states the risk.

## [0.1.0-alpha.31] - 2026-12-11

This pre-release is about the clients. It fixes the first wave of findings from the UI audit: approvals get cards in the channel and a waiting count, the talk control and voice chips say what is happening in words rather than colour alone, threads and direct messages keep your place, and phones keep their controls in reach. Channels and direct messages get their own notification settings, and the server can now save your personal voice mutes and volumes, set from the CLI for now. Reload open browser tabs after upgrading to get the new web client.

**Back up each server before upgrading from alpha.30.** Migrations 69–71 apply automatically at startup: they record the server's member-permission setup choice and keep existing servers' permission values (#2674, #2675), and add per-channel notification settings (#1831) and saved personal voice mutes and volumes (#2630). An older binary refuses the migrated database, so rolling back to alpha.30 needs the pre-upgrade backup. See [Upgrade and rollback](docs/deploy.md#11-upgrading-and-rolling-back).

**Upgrade the desktop app with the server.** A packaged desktop accepts only the server release it was built for.

### Added
- **Notification settings for each channel** (#1831). Open **Notifications…** in the channel menu to use your default or get alerts for all messages, mentions only or none. You can also mute the channel for a set time or until you turn it back on.
- **Direct-message notifications in the browser and desktop app** (#2025). **Mentions and direct messages** includes DMs, and you can mute individual conversations in notification settings. Select a DM alert in Conch to open its conversation.
- **Manage profile pictures from the CLI** (#2599). Use `conch avatar set` to upload a picture, `conch avatar show --out` to save a copy, or `conch avatar remove` to take it down. Operators with `manage_members` can use `conch admin principal avatar-remove` to remove another person's picture.
- **Save personal voice mutes from the CLI** (#2630). Use `conch voice mute`, `unmute` and `mutes` to manage your saved preferences without joining voice. `/v1/voice/preferences` also stores a volume for each participant. The browser, desktop and phone clients don't apply saved mutes or volumes to playback yet.
- **Choose open or restricted member permissions on a new server** (#2675). Use `--members` at server bootstrap or choose later with `conch admin permissions setup`. The restricted choice keeps members from creating channels or member links and hides the server-wide directory from them.
- **Open approvals have cards above the channel chat** (#2688). The cards show the request, choices and deadline, and let people with permission submit a decision and reason. When the approval closes, the card shows the server's recorded outcome.
- **See how many approvals are waiting for your decision** (#2689). The Notifications button shows the total and channel rows show their own counts. Choose a request under **Needs your decision** to open its card.

### Changed
- **Approval gates fail closed** (#2672). The server keeps a registry of the tables that link an approval to an action it authorizes. At startup it checks the database schema against that registry and refuses to start if they disagree, naming the table. A decision on an approval linked through an unregistered table is refused and recorded in the audit log. Nothing changes for a server whose schema matches.
- **Existing servers keep their permission settings on upgrade** (#2674). Migration 69 saves the effective values for configurable role permissions and records them in the audit log. The permissions response reports the setup choice as `existing` for those servers.
- **Threads open with their heading and Close thread in view** (#2685). On a phone, the thread opens in its own view, and closing it takes you back to the same place in the channel feed.
- **Stop watching is a labelled button** (#2694). It replaces the bare × on a watched stream, and a lone stream on a small landscape phone keeps its full picture height.
- **Sound settings put each checkbox on its own row** (#2707). Each row is at least 44 pixels tall on narrow screens and touch layouts.
- **Choose a profile picture beside a preview of your current one** (#2708). **Choose picture...** opens the PNG or JPEG picker and works from the keyboard.

### Fixed
- **The phone voice roster highlights people as soon as they start sending** (#2660). The ring can appear before LiveKit detects speech.
- **Your voice roster and channel list update as soon as you leave** (#2681). The client takes you off the lists while waiting for the server's update if this was your only connection to the room.
- **The Watch only button explains what it does** (#2682). The hint beside the button says you can hear the room and see shares with your microphone off.
- **Watch stream stays within reach in the desktop app** (#2683). A single stream preview shrinks to leave room for its title and button when the stage is short.
- **Jump to latest counts the channel messages below you** (#2684). The button also appears when you scroll back through messages you've already read. Select it to return to the bottom.
- **Direct messages have a clearly marked text box** (#2686). **Write a message…** appears in the box, with a labelled **Attach** button where uploads are available.
- **The Direct messages panel explains why the inbox is unavailable** (#2687). For example, it says when the server lacks DM support or when you need to use your own password or a device link you made.
- **Notification settings hide the enable button after permission is denied** (#2690). The page points you to your browser settings to allow notifications again.
- **The talk control says what it is doing, in words** (#2691). On a phone the voice button says **Sending** while you transmit, and Hold to talk says **Talking** where there is room, and the channel that hears you stays visible. With the camera on, "Camera on" stays and "Sending" shows beneath it. Screen readers hear "Waiting for the server" and then "Sending". On narrow screens with large text the strip's controls wrap rather than push Leave voice off screen, and the browser's talk-key warning sits beside the voice state.
- **Speaking, muted and deafened show as words on voice chips** (#2692). Each other person's chip has a small line under their name that reads **speaking**, **muted** or **deafened**; muted or deafened wins. Chips keep their size when someone starts or stops talking. In the channel list, a speaker's dot gets a ring and screen readers hear "speaking".
- **Leave voice stays reachable while watching a stream on a phone** (#2696). The Voice view can scroll the controls clear of the bottom navigation.
- **One composer while a thread is open** (#2698). The thread has its own labelled composer and the channel's composer is hidden beneath it. On a phone, closing a full-page thread returns the channel feed to where you were.
- **Opening a direct message keeps your channel in view** (#2699). The channel stays highlighted in the list, and its Members panel steps aside while the conversation is shown. A wide Members column comes back when you return to the channel; a narrow window's drawer stays closed.
- **Removing a message asks with a clearly destructive button** (#2701). **Remove** is styled apart from **Cancel**, and focus starts on Cancel, so Enter alone removes nothing.
- **The Members panel keeps its rows in place as direct messages load** (#2702). Both member lists use the same compact **Message** button, and its arrival also leaves an open profile card in place.
- **The phone header shows the server and your voice state** (#2704). The server's address appears beside the connection and voice status; on screens narrower than 360 pixels it may be shortened, and Settings shows it in full.
- **The Aa button is easier to tap in phone chat** (#2705). It now matches **Attach**, **Add emoji** and **Send** at a minimum of 44 pixels wide.
- **Sign-ins are easier to tell apart** (#2706). **Your sign-ins** uses device names when available and numbers entries that would otherwise look alike. When you end another sign-in, the confirmation shows its name and start time.
- **Password sign-in errors appear with the password form** (#2714). Opening **Operator or script?** clears the ordinary password error and keeps any instruction to wait before retrying.

### Security
- **Switching servers in the desktop app ends a window-only operator sign-in** (#2724). Conch asks before switching and tries to revoke that sign-in at the server. Kept sign-ins stay saved, and Conch retries restoring them when their server is unreachable.
- **The desktop app tries to revoke a sign-in that a profile switch interrupts** (#2736). If you switch profiles while a newly issued or rotated sign-in is still being checked, the app now asks the server to revoke that token instead of dropping it unrevoked. If the server can't be reached, the revocation may not complete.

### Linux desktop app

- **Experimental.** The x86_64 `.deb` is a technical preview pending real-device acceptance ([#1603](https://github.com/njdaniel/conch/issues/1603)). It targets Pop!_OS 24.04 with COSMIC on Wayland and Ubuntu 24.04 with GNOME.
- **Verified on.** Nick verified global push-to-talk through XWayland on his Pop!_OS 24.04 COSMIC Wayland machine on 2026-12-08 ([#2632](https://github.com/njdaniel/conch/issues/2632)). The packaged app still awaits the full real-device acceptance run. See the [Linux desktop capability report](docs/reviews/linux-desktop-capabilities.md).
- **Not supported.** X11 screen sharing. ARM64 packages, AppImage, Flatpak and RPM are not offered.
- **Not tried.** The packaged app's install and upgrade, keyboard and Mouse 4 push-to-talk, Wayland screen sharing and share sound, tray, notifications, lock and suspend, and saved sign-ins await recorded acceptance runs.
- **Known issues.** Share sound can feed call audio back to listeners through an audio relay or a Conch call in a browser tab ([#1999](https://github.com/njdaniel/conch/issues/1999)). In CI, one push-to-talk test (saving a mute key on a second keyboard) fails about one run in three; the cause is open ([#2780](https://github.com/njdaniel/conch/issues/2780)).
- **Verify the download.** Run `sha256sum -c --ignore-missing checksums.txt` and look for `conch-desktop_0.1.0.alpha.31_amd64.deb: OK`. Then verify the attestation for `v0.1.0-alpha.31` using the [Linux desktop tester guide](docs/desktop/linux.md#verify-the-download).

## [0.1.0-alpha.30] - 2026-12-09

This pre-release is about streaming and voice. Anyone who can see a channel's voice roster sees who is **LIVE**, and up to four eligible remote streams can show silent previews. Share sound is on by default again on Linux. The Wayland picker supplies no window title, so Conch can automatically share sound from a different app. Check the source in the share strip. A public **Get Conch** page lists the downloads. Reload open browser tabs after upgrading to get the new web client.

Alpha.28 and alpha.29 were tagged but never published: alpha.28 failed its release build on a flaky test (#2652) and alpha.29 on a transient Android build-tool download. Upgrade directly from alpha.27 to alpha.30.

**Back up each server before upgrading from alpha.27.** Migration 68 applies automatically at startup: it adds the profile-picture table and an index on messages by author (#2596). An older binary refuses the migrated database, so rolling back to alpha.27 needs the pre-upgrade backup. **Production promotion still requires a passing migration rehearsal**, and restamping migrations 61–67 (#2505) changed the bytes of `migrations.lock`, which the evidence gate compares. See [Upgrade and rollback](docs/deploy.md#11-upgrading-and-rolling-back) and [Promotion evidence](docs/deploy.md#promotion-evidence).

**Operator upgrade.** On the deployment workstation, rename `server.env` to `server-production.env` and set `CONCH_SERVER_ENV=production`. If you run staging, use a separate `server-staging.env` with `CONCH_SERVER_ENV=staging` and staging credentials (#2513). Pass `--env production` or `--env staging` on deploy commands, pin the verified SSH host keys in the matching `known_hosts` files, and initialize `/etc/conch/environment` on each existing droplet. See [Workstation migration](docs/deploy.md#workstation-settings-and-credential-custody) and [Identify the droplet](docs/deploy.md#identify-the-droplet).

Before the first upgrade, sync the new deployment scripts with `conch-server --env production sync --scripts-ref <reviewed-ref>` and convert the existing droplet to per-instance release pointers (#2514, #2515). For production, pass the approved digest from `evidence-check` as `--candidate-sha256` (#2517). If you use the nightly backup pull, migrate its destination and restart its timer after a successful production pull. See [Per-instance pointer migration](docs/deploy.md#convert-an-existing-droplet-to-per-instance-pointers) and [Backup-pull migration](docs/deploy.md#off-site-option-b-pull-to-a-workstation).

**Upgrade the desktop app with the server.** The packaged alpha.27 and alpha.30 desktops each accept only their own server tag. Linux desktop share sound requires `conch.voice_control.v5` (#2557). An older helper can still negotiate voice, but shares are silent. The new helper also speaks v1–v4.

**Desktop downgrade after choosing a sound source.** Manually choosing an app for Linux share sound saves `shareAudioApp` in `profiles.json` (#2557). Alpha.27 and older desktops treat profiles containing that field as unreadable. See [Downgrade recovery](docs/desktop/linux.md#downgrade).

### Added

- **On-demand staging runbook** (#2516). Operators can verify a tagged alpha with the packaged desktop on an isolated droplet and check that teardown leaves production resources intact.
- **Linux CI image publication** (#2519). CI builds and attests the Ubuntu 24.04 image by digest and prints the package inventory for review.
- **Attested Linux development binaries** (#2521). The **Dev artifacts** workflow publishes `dev-<sha>` artifacts with `conchd` and `conch` for amd64 and arm64 after green pushes to `main`. Artifacts are kept for 14 days.
- **LIVE beside everyone sharing a screen** (#2555). A red LIVE pill appears beside each sharer under the voice channel in the channel list, visible to anyone who can see who is in the channel, and in the voice panel and on the sharer's tile. It comes and goes with the share, and its accessible name says the person is sharing their screen.
- **Silent stream previews** (#2556). The browser and desktop voice panels preview up to four eligible remote streams. Phones show periodically refreshed stills, data saver disables previews, and streams without a low-resolution layer keep a static card. The desktop starts previews only when it already has an active screen-share connection from sharing or watching.
- **A public Get Conch page** (#2594) links release downloads for Windows, Linux and Android, a CI preview guide for macOS, and browser access where served.
- **Profile pictures in the browser** (#2596, #2597). Members can set, replace or remove their picture under **Settings → Profile picture** and see pictures across the browser client. The API also exposes `PUT`, `GET` and `DELETE` for a member's own avatar, and an operator with `manage_members` can remove another member's picture (only an owner can remove an owner's). The server accepts PNG or JPEG, decodes one upload at a time under an estimated 160 MiB per-decode limit, stores a freshly encoded PNG with none of the upload's metadata, and rate-limits uploads (30 attempts and 10 successful changes a day). Member rows include `avatar_sha256` when a picture is set. CLI commands for pictures come in a later release.
- **Profile pictures in the desktop app** (#2598). Members can set, replace or remove their picture and see other members' pictures. Avatar requests go through the desktop main process, which keeps the sign-in token out of the renderer.
- **Your own mute and deafen show on your browser call tile and on your roster chip in both clients** (#2607).
- **Mute and deafen are visible to others in voice** (#2614). The browser and desktop show the reported state on roster chips and call tiles. A muted participant no longer shows as transmitting.
- **Linux desktop screen sharing runs end to end in CI** (#2639). The packaged app shares under headless Wayland through LiveKit, and a separate browser checks the received screen and sound.
- **Get the desktop app from the browser** (#2662). A dismissible **Get the desktop app** banner and an entry under **Settings → Help** link to [conchvoice.com](https://conchvoice.com). The banner stays hidden on phone layouts and during calls.

### Changed

- **Environment-aware deploys** (#2513, #2514, #2515, #2517). Staging and production use separate credentials, and every deploy names its environment. Upgrades verify the release attestation on the workstation and journal per-instance outcomes after verification. Each instance has its own release pointer for canary rollouts, and each candidate carries attested promotion evidence.
- **The separate-droplet staging walkthrough now runs through `ops/conch-staging`** (#2545). The script records created resources, verifies published alpha releases, and resumes teardown using exact resource identities and saved production inventories.
- **Same-host staging runs through `conch-server --env staging`** (#2553). Creating or removing the staging instance on the production droplet briefly interrupts production voice because both use the same LiveKit service.
- **Linux screen shares offer one app's sound by default again** (#2554, #2557, #2561). **Share with sound** starts checked unless the profile saved sound off. Conch tries to match the window title to a playing app when a title is available. It can fall back to the only eligible app playing, or for an untitled pick reuse the last app you chose if it appears in the first nonempty app list while the source is undecided. **Sound from** opens when no source is selected, including when the title is ambiguous or no eligible apps are playing. If none are playing, an app that starts later may be picked automatically. Use **Change** to switch sources during the share. **Whole computer (except the call)** requires an explicit choice. Uncheck **Share with sound** for a silent share, or start the desktop app with `CONCH_LINUX_SHARE_AUDIO=0` to turn share sound off.
- **Screen shares default to Source at 60 fps, up to 4K** (#2591). Desktop and browser shares keep any saved supported choice. The desktop picker also offers 60 fps at 720p.
- **Linux push-to-talk uses one binding across servers** (#2632). The app carries forward the first complete saved binding and tells you in the voice dock when the key is unset or the keyboard or mouse cannot be read.

### Fixed

- **Linux share sound excludes playback from other Conch desktop helpers** (#1999). Their call audio stays out of automatic app selection and the whole-computer mix. Browser calls and audio relays can still be captured.
- **A removed screen companion stays removed** when a presence poll was already running (#2481), and companion permission changes read the live subscribe permission (#2524).
- **A stale reaction summary can no longer overwrite a newer one** (#2562). The server timestamps the summary when it pins the database snapshot.
- **Desktop: a paused server says why** (#2580). When the app pauses sign-in because a server's version was not tested with it, the server's row names both versions and says a saved sign-in is kept. A release build links to the releases page and suggests asking the server's operator which app release to use; a test build points at its compatibility list (desktop/build/compat.json): it says the list lacks the server's version, or, when the server names none, to check the server's version against it. The row no longer shows "not signed in yet".
- **Names under a voice channel line up on the left** (#2587).
- **The Source 60 caution** shows only in the share quality menu and no longer adds a row to the desktop voice panel (#2604).
- **Voice on phones** (#2608, #2618). A watched stream's header keeps its quality readable, and narrow grid tiles fit their names and badges.
- **Cancelled profile-picture uploads stop waiting for the decoder** (#2636). The server handles a cancelled wait with the retryable `avatar_busy` response (HTTP 503).
- **Linux push-to-talk works through XWayland without a permission step** (#2657). **Set talk key** can save the binding when the helper uses XWayland because it cannot open the input device. The desktop passes `DISPLAY` and `XAUTHORITY` to the helper under the private names `CONCH_VOICE_X11_DISPLAY` and `CONCH_VOICE_X11_AUTHORITY`. If XWayland misses a key release, transmission ends at the 30-second ceiling.

### Security

- **Channels created by agents through the admin door start empty** (#2256). Workflows that relied on implicit membership must arrange membership explicitly when the agent needs to join.
- **Release evidence requires seed and rollback tags to point to commits on main's first-parent history** (#2540).
  Seed tags and rollback targets without verified evidence directories must also point to a commit named by a verified checksum attestation's signing certificate.
- **Release evidence checks now verify seed and prior deployment executable digests** (#2541).
  A baseline that conflicts with a confirmed tag leaves the instance unknown until it is confirmed again.
  Invalid instance names cannot add production targets.
- **Voice helper: serde_json 1.0.157** for RUSTSEC-2026-0649 and RUSTSEC-2026-0650 (#2620).

### Linux desktop app

- **Experimental.** The x86_64 `.deb` is a technical preview pending real-device acceptance ([#1603](https://github.com/njdaniel/conch/issues/1603)). It targets Pop!_OS 24.04 with COSMIC on Wayland and Ubuntu 24.04 with GNOME.
- **Verified on.** Nick verified global push-to-talk through XWayland on his Pop!_OS 24.04 COSMIC Wayland machine on 2026-12-08 ([#2632](https://github.com/njdaniel/conch/issues/2632)). The packaged app still awaits the full real-device acceptance run. See the [Linux desktop capability report](docs/reviews/linux-desktop-capabilities.md).
- **Not supported.** X11 screen sharing. ARM64 packages, AppImage, Flatpak and RPM are not offered.
- **Not tried.** The packaged app's install and upgrade, keyboard and Mouse 4 push-to-talk, Wayland screen sharing and share sound, tray, notifications, lock and suspend, and saved sign-ins await recorded acceptance runs.
- **Known issues.** Share sound can feed call audio back to listeners through an audio relay or a Conch call in a browser tab ([#1999](https://github.com/njdaniel/conch/issues/1999)). A browser call can go out with that browser's sound or with whole-computer sound.
- **Verify the download.** `checksums.txt` now uses the same `.deb` filename GitHub serves, `conch-desktop_0.1.0.alpha.30_amd64.deb` (#2506). Run `sha256sum -c --ignore-missing checksums.txt` and look for the downloaded `.deb`'s own `OK` line. Then verify the attestation for `v0.1.0-alpha.30` using the [Linux desktop tester guide](docs/desktop/linux.md#verify-the-download).

## [0.1.0-alpha.27] - 2026-12-04

`v0.1.0-alpha.25` and `v0.1.0-alpha.26` were tagged but never published: alpha.25's release run could not record the Android signing approval and was cancelled, and alpha.26's failed a test timeout in the release build. Their notes are folded into this release, which also carries the fixes merged since.

This pre-release adds kept operator sign-in on trusted desktops and two ways back into an account after a forgotten password (#2257). It also adds announcement channels and tightens voice privacy when you leave. Reload open browser tabs after upgrading to get the new web client. **Upgrade the desktop app with the server.** A packaged desktop accepts only the server release it was built for.

**Back up each server before upgrading from alpha.24.** Migrations 61–67 apply automatically at startup. They add expiry for pending DM files, prevent reuse of channel file ids, and add support for kept operator sign-ins, recovery requests, channel posting settings, recovery codes and principal external references. An older binary refuses the migrated database. Rolling back requires the pre-upgrade backup. See [Upgrade and rollback](docs/deploy.md#11-upgrading-and-rolling-back).

**Kept operator sign-in is available by default** (#2430, #2433). `CONCHD_OPERATOR_KEEP_SIGNIN` defaults to `on`, and each operator opts in on a trusted desktop. Set it to `off` and restart `conchd` to disable the option and revoke saved operator sign-ins. See [Keeping an operator signed in on desktop](docs/deploy.md#keeping-an-operator-signed-in-on-desktop).

**Uploads now have per-account limits** (#2322, #2407, #2448). `CONCHD_MAX_TOTAL_UPLOAD_BYTES` defaults to 1 GiB across attached and pending uploads in channels and DMs. Pending uploads also have separate limits of 50 files (`CONCHD_MAX_PENDING_UPLOADS`) and 100 MiB (`CONCHD_MAX_PENDING_UPLOAD_BYTES`), and expire after 24 hours (`CONCHD_PENDING_UPLOAD_TTL`). Set a limit to `0` to remove it or the TTL to `0` to keep pending uploads until they are used or removed. Operators with `manage_members` can see each account's usage against the total cap in **Admin → Members**.

**Restoring a backup invalidates every recovery-code set** (#2441, #2453). Generate fresh codes after signing back in. **Recovery email is unavailable in this release.** Operator-assisted requests and recovery codes work without a mail service. See [A member who forgot their password](docs/deploy.md#a-member-who-forgot-their-password).

### Added
- **Keep an operator signed in on a trusted desktop** (#2430, #2433). With protected credential storage and an enrolled authenticator, select **Keep me signed in on this computer** at sign-in. The saved sign-in expires after 14 days without use or 30 days after issuance, whichever comes first. Sensitive actions still ask for a recent sign-in proof. End the saved session in **Settings → Your sign-ins**.
- **Ask an operator for a password reset** (#2428, #2434). On web and desktop, **Forgot password?** shows the server's recovery instructions and lets members submit a request. An operator with `act_as_members` can verify the member's identity and issue a one-use, ten-minute reset link from **Settings → Server administration → Recovery requests**.
- **Reset your password with a recovery code** (#2441). Generate ten one-time codes in **Settings → Password → Recovery codes** or with the CLI. Conch shows the set once and later shows how many codes remain. Use one from **Forgot password? → Use a recovery code** to choose a new password.
- **Announcement channels** (#2429). **Restrict posting** limits posts, replies, edits and uploads to joined channel managers, operators and agents granted posting in that channel. Members can still read and react. The server enforces it on the posting, reply, edit and upload paths, and refuses hooks.
- **Renew a live credential's fixed expiry over REST** (#2437). An operator with `act_as_members` can move a fixed-expiry credential's deadline earlier or later, to any future time, without rotating the bearer or interrupting active voice sessions. Renewing a credential another operator issued needs owner standing. Renewable, idle-expiry, kept, expired and revoked credentials are refused. The change is audited.
- **Retry principal creation with an external reference** (#2436). Provisioners can supply an optional `external_ref` over REST. Retrying with the same reference and kind returns the same principal even if it has been renamed, disabled or hidden.
- **See per-account upload usage** (#2448). **Admin → Members** shows bytes used and the cap for each account, counting channel and DM uploads, including pending files.
- **Pull off-site backups to an operator's workstation** (#2379, #2396). The optional nightly pull verifies archives and checks their freshness. The timer starts disabled. In pulled mode the server's backup job fails if it sees no recent pull login. Encrypted pulls can stage plaintext in memory. See [Off-site option B](docs/deploy.md#off-site-option-b-pull-to-a-workstation).
- **Signed Android preview for testers** (#2354). The release includes a sideloadable APK with app id `com.gankbears.conch` for Android 12 or later. See [Conch for Android](docs/mobile/android-install.md).

### Changed
- **Unsent uploads expire and count toward storage limits** (#2322, #2407). Sending a pending file frees its pending allowance. Its bytes still count toward the total cap. The expiry sweep removes abandoned uploads and audits the cleanup.
- **A client that disconnects mid-request is no longer logged as a server error** (#1989, #2485). A cancelled channel lookup logs at debug level; store failures and server-side timeouts still log as errors.
- **More reliable CI for releases** (#2390, #2391, #2397, #2414, #2420, #2380, #2403, #2425, #2466, #2473, #2477, #2244, #2457, #2468, #2489, #2493, #2495). The merge queue takes approved PRs one at a time on their tested heads and requires a passing dogfood check for approval-path changes; a PR that has ever carried the approval-path label stays approval-path, and after a PR-description fix the newest `issue-reference` and `changelog-fragment` runs decide, so no new commit is needed. The p3-local tests judge a run by its own processes and print a redacted output tail on failure. Flaky tests run in a nightly quarantine, with a 14-day release limit unless waived, and download retries are limited to transient failures.

### Fixed
- **The run list stays current** (#2418). A late snapshot no longer takes a live run back to an older state.
- **Channel file ids are never reused** (#2407). Deleting a file can no longer make its old id point to a later upload.
- **Setting a talk or mute key on Windows no longer cancels itself** (#2480). A click on "Set talk key" right as the key setup opened could be undone a moment later, so no key was captured; the capture now stays on.
- **Desktop Leave finishes cleanly during a reconnect** (#2426, #2451). The voice helper gives the reconnect a bounded time to settle before closing the room, and the app keeps the helper's event connection open until it exits.

### Security
- **Demotion ends operator setup authority** (#2447). Demoting an operator revokes their setup credentials and spends unredeemed setup tokens, so they can no longer use them to replace the account's password.
- **Administrative writes re-check permission in the database transaction** (#2410). Channel and principal creation, net changes, guest removal, conversion permits and sign-in-link closure now refuse the write if permission was lost before it ran. Owner protections for renames and net member removal are checked in the same transaction.
- **Recovery-code resets are rate-limited and require an authenticator for operators** (#2441, #2456). Generating codes requires a recent proof on your own sign-in. The server stores only hashes, limits attempts by network address and failed attempts by account name, and gives a generic refusal for invalid recovery details. A successful reset revokes existing sign-ins and invalidates the whole set.
- **Desktop Leave stops local media from reaching LiveKit** (#2451, #2454, #2471). Leaving immediately stops new microphone and shared-audio frames and ends screen capture, including when a reconnect or screen picker is in flight.
- **Desktop voice CI keeps credentials out of failure logs** (#2443, #2446). Failures report the step, timings and any leak match counts and line numbers. Raw helper output and matching lines stay out of the logs.

## [0.1.0-alpha.24] - 2026-12-01

This pre-release updates the server, web client and desktop app together. Reload open browser tabs after upgrading to get the new web client. **Upgrade the desktop app with the server:** a packaged desktop accepts only the server release it was built for.

**Back up each server before upgrading from alpha.23.** The database gains migrations for direct messages and for the credential sweep below. See [Upgrade and rollback](docs/deploy.md#11-upgrading-and-rolling-back).

**Deciding an administrative approval now takes the action's permission** (#2294). When an AI administrator's gated action needs approval, a plain member with `can_decide` can no longer approve it. For example, `disable_member` needs `manage_members`, so only an operator or owner who holds that permission can decide it. The person who requested an approval can't decide it unless they are an owner. A credential someone else issued decides only if its issuer still holds the permission. Ordinary approvals are unchanged. If your approval channel's deciders are plain members, move the approvers to operators or owners before upgrading.

**`conchd ai-admin create --channel` refuses a channel whose deciders lack `manage_members`** (#2313). Use a channel whose deciders are operators or owners. Related: a member link that names landing channels now needs approval, and so does lifting a brake (turning an invite or voice permission on).

**The upgrade revokes some agent credentials once** (#2295). A one-time, audited sweep (migration 60) revokes agent credentials and hooks whose issuer lacked the authority the agent carried. Credentials made by owners, by the host or by the agent itself are kept. If an agent stops working after the upgrade, issue it a new credential.

### Added
- **Private calls, in the browser and the desktop app** (#2032, #2033, #2041, #2034). Start a call from a direct message with **Call**. The other person sees **Answer** and **Decline**, and you see **Cancel** while it rings. Media starts only after an explicit join, and answering from channel voice asks before leaving it. Busy, offline and blocked all show as one "unavailable".
  - **Ringing reaches the right devices** (#2031): it rings eligible sessions, dismisses the other tabs when one answers, declines or cancels, and restores the call on reconnect. A call ends when a person loses access or a block takes effect.
  - **Mute and push-to-talk work in browser calls** (#2034). They use your saved microphone and voice mode. In push-to-talk, nothing is sent until you hold the key.
  - **The desktop app joins calls through its voice helper** (#2041). Switching from channel voice to a call asks first, and hanging up, a server-side end or losing the helper stops the call.
  - Calls need LiveKit, as channel voice does. Messaging works without it.
- **Local direct messages** (#2021, #2022, #2026, #2027, #2023). The web client has a Message action on profiles and member rows, an inbox with unread counts, and a transcript with send, edit, remove and retry. Read marks and a changes feed keep devices in step.
  - **Updates arrive live** (#2253). One connection per tab applies new messages and edits without a reload. It polls every 15 seconds only while that connection is down.
  - **Attachments in DMs** (#2023). Upload and download are limited to the two people in the conversation. Agents, guests and act-as sessions are refused. Files stay readable after a block, and a removed message's files go with it.
  - **The operator's per-person DM switch** (#2243). An operator with `manage_members` can turn DMs off for one person, and it takes effect at once, including ringing calls.
  - **The server-wide DM switch and each member's contact preference** (#2235). Sends and edits honour both.
  - `whoami` reports a `dm` capability (#2232), so the web client skips DM requests for operators, agents and act-as sessions instead of logging a 403 on every page load.
- **A blocked person can't tell they are blocked** (#2238). A block no longer silences a person's own read marks or sent messages, so their view looks the same as when the other side set "nobody" or DMs are off.

### Changed
- **Direct-message ids count per conversation** (#2236), so one conversation's activity no longer shows in another's ids. A migration renumbers existing DM messages and needs the backup above.
- **Desktop: Check again re-reads a kept sign-in** (#2258) that was skipped at launch, for example because the keyring was locked and then unlocked. A failed save or restore while the window is in the tray shows when it reopens and in the tray status. When the sign-in wasn't restored because the server is not compatible with the app, the app says so and keeps the saved sign-in. **Keep me signed in** isn't pre-checked when protected storage is unavailable.
- **The notice for an old Linux desktop sign-in gives steps that work** (#2226): **Settings, Your sign-ins, End this sign-in**, **Sign out everywhere**, or ask an operator. The old text said to sign out on another device, which ends only that device's sign-in.

### Fixed
- **"Who can message me" now shows** (#2251). The web client wasn't reading the contact preference, so the selector stayed hidden.
- **A private-call join no longer drops when the other person enters the room** (#2302). The join is tied to the call, not to its revision.
- **Desktop calls survive a reload** (#2254). An invite or cancel reply still in flight is kept and acted on: a ringing call is cancelled and an accepted one is hung up.
- **A call vanishes from the lobby when it should** (#2282). When a change in who can see whom hides a call, an open stream is sent a fresh snapshot, and an outsider never learns of the call.
- **Desktop sign-out revokes a saved sign-in that was never loaded** (#2279). If the keyring was locked, the server unreachable or the sign-in held for compatibility, signing out or removing a server now still ends the saved sign-in at the server, and says so if it couldn't.
- **DM requests no longer carry a replaced credential** (#2312, #2317, #2321). In this release's DM client, a read or retry sent during a password change could carry the old credential. It now waits for the replacement, for at most 30 seconds from the change's start, then sends the credential still in force. A desktop file save open across two credential changes reports "stale" instead of signing the window out. This was found and fixed before it shipped.
- **Voice options closes when the window narrows** (#2203), including the browser's, which could stay open until a later resize.
- Test and release-process fixes (#2280, #2283, #2309, #2311, #2036) that don't change behaviour: an isolation check that matched a random id, flaky smoke and voice-report tests, an end-to-end test of private calls and DMs, and download retries when fetching the voice toolchain.

### Security
- **Deciding a gated approval re-checks authority at decision time** (#2287). The decider must hold the action's permission now, a vote stops counting if its decider loses it, the requester can't decide their own request unless an owner, and an act-as credential decides only if its issuer holds the permission. Unmapped actions are refused.
- **Act-as never gives an agent more than its issuer holds** (#2286). An operator without `read_audit_log` could mint a credential for an AI administrator that had it and export the audit log through the admin door. Minting, rotating and hooks for an agent now need the issuer to hold every permission the agent carries. Using the credential does too. Widening an agent's permissions revokes the credentials others issued for it. Owners, the host and self-issue are unchanged.
- **Authority writes re-check permission inside the database transaction** (#2306). Credential create, rotate and revoke, hook create and revoke, disable, enable and hide, agent permission changes, join settings and the start of an audit export are refused if the permission is removed between the check and the write. Changing a person's invite permission and the server's invite settings are re-checked too, and an owner's protection is read in the same transaction. The remaining writes are tracked in #2316.
- **AI-admin approval channels need deciders who hold `manage_members`** (#2307), and lifting an invite or voice brake is gated, failing closed on missing or malformed parameters.
- **Linux desktop deletes an exposed saved sign-in without reading it** (#2227). A saved sign-in file with group or other permission bits is deleted unread at startup, and the notice above tells the person to end it.

## [0.1.0-alpha.23] - 2026-11-27

This pre-release updates the web client, the desktop app and the server. Reload open browser tabs after upgrading to get the new web client. **Upgrade the desktop app with the server:** a packaged desktop accepts only the server release it was built for, so an alpha.22 desktop refuses an alpha.23 server, and the reverse. There are no schema version changes and no database migrations since alpha.22.

**Some Linux desktop testers will need to sign in again** (#2217). Alpha.22 and earlier could save a member's sign-in with Chromium's built-in key (`v10`), which offers no real protection. At startup the desktop tries to end those sign-ins at the server and deletes the local copies even if the server is unreachable. If the app says it couldn't end a sign-in, it may still be active on the server, and once the local copy is deleted the app won't retry. End it under **Settings → Your sign-ins**, use **Sign out everywhere**, or ask an operator to revoke it. Signing out on another device ends only that device's sign-in, and the app's own message wrongly suggests that (#2226). The sweep also deletes, unopened, any saved sign-in file with group or other permissions, including keyring-sealed ones, without ending it at the server (#2227). The same steps apply.

### Added
- **Keep me signed in on this computer** (#2077) is a desktop sign-in option, including in the Windows preview. Windows uses its own credential protection for your account. Linux protects saved sign-ins with the system keyring. On Linux the box is shown and checked even when the app says it can't keep the sign-in, and a locked or slow keyring that unlocks before you sign in can still save it. Uncheck the box for a sign-in that lasts until the app quits (closing to the tray keeps it running); test persistence with a full quit and relaunch. **Check again** rechecks the keyring. Operator sign-ins last only for the current window (ADR-012).
- **A preview of what you're sharing** (#2197). When you share through the browser, your tile shows a small live thumbnail. The title names the capture type ("your entire screen", "a window" or "a tab") when the browser reports it. **Hide preview** / **Show preview** toggles it for the session. The preview comes from the local capture, with no extra upload.
- **What’s being shared** (#2083) appears in the Linux share strip during a share with sound. To test it, start the desktop with `CONCH_LINUX_SHARE_AUDIO=1`, choose **Share with sound**, play audio in another app, then open **What’s being shared**. It appears only once the helper reports at least one stream. Share sound stays off by default because a share with sound can still carry the call's own audio (#1999). It lists up to 50 streams by app and media name, each marked **captured** or **excluded** with the reason. Live PipeWire testing and rules for excluding apps that replay call audio and limiting capture to the chosen app are still pending.

### Changed
- **The voice strip says what others hear in one phrase** (#2198). It shows "Push to talk: not sending", "Sending", "Open mic: sending", "Open mic: not sending", "Muted: not sending" or "Waiting for the server".
  - The amber "Microphone in use" chip beside "Not transmitting" is gone. Voice options says "This page is using your microphone." while it is held. The strip says "Microphone off" once.
  - The roster shows one badge, "speaking" or else "sending", as a dot that can't resize the chip (#2211).
  - The talk-key and sharing help lines are behind an "About talking and sharing" button, shown only when there is something to say.
  - A brief notice says who stopped sharing a share you were watching, in the share stage or in the voice strip when the stage is gone. On phones, the duplicate "Watching …" heading is gone.
- **Voice options is a panel over the page** (#2189), not an inline block that pushed the layout.
  - Escape, an outside press or the Voice options button closes it, and it works by keyboard. The phone sheet and the desktop app also show a **Close** button. In the browser, the first Escape during talk-key capture only cancels the capture; in the Linux desktop app, Escape closes key setup.
  - Where there isn't room for the panel, as on most phones, it's a modal sheet.
  - It closes when the window narrows, when you go to Chat, and when you leave voice.
  - **The desktop app's Voice options behaves the same way** (#2195). Its talk-key and mute-key setup moves focus in when it opens and back when it closes. It never takes focus or keys from somewhere you've moved to (#2220).
- **A watched screen share fits its stage at every size** (#2187). In the single-share overlay, the controls fade after 3 seconds and return on pointer movement, a tap or keyboard focus. The first tap on faded controls just brings them back. In other layouts, the first press activates the control. **Tap to play sound** appears in the controls row in compact mode and on the picture otherwise.
- **The share quality menu stays on screen** (#2188), and **choosing an option no longer moves the list under the pointer** (#2194). The checked option is marked with ✓, which stays visible in high-contrast mode.

### Fixed
- **A muted person's own roster no longer shows them as "speaking"** (#2186).
- **The Members drawer keeps keyboard focus inside it** on phones and narrow windows (#2196). Tab wraps inside the drawer, Escape and the backdrop return focus to Members, and shortcuts such as Ctrl+K don't act on the page behind it. On a phone, **Open run** closes the drawer, switches to Chat and focuses the run detail.
- **The voice controls no longer jump on a phone** (#2202, #2210, #2211): the roster's row, and your own chip in it, is held from the first in-voice frame; joining Watch-only doesn't reflow them; and Hold to talk doesn't move when someone starts speaking.
- **Screen-share quality** (#2157). Browser captures up to 854 pixels on the long edge are capped at 2 Mbps. On older servers, saved 480p and 1440p choices fall back to 720p and 1080p, respectively.
- After a permission change in voice, browser and desktop read presence the same way and retry a brief failure (#2162, #2164, #2167); a successful read keeps the roster on screen during reconnect and keeps 480p, 1440p and the current share quality. Chat scrollers keep hidden text clipped and stay pinned to the end when their width changes (#2168, #2173).
- **Hidden Chat no longer adds page scrolling** on short phone Voice views (#2171).
- **The voice presence socket waits for the new credential during a password change** (#2157), instead of using the one being replaced.

### Security
- **Linux desktop removes legacy sign-ins saved with Chromium's built-in key** (#2217). The app tries to end them at the server and deletes the local copies even if the server can't be reached. Once the local copy is deleted, it won't retry. If the old sign-in may still be active, end it under **Settings → Your sign-ins**, use **Sign out everywhere**, or ask an operator to revoke it. Group- or world-readable sign-in files are deleted unopened and not ended at the server (#2227). The desktop now requires real keyring protection to report a Linux sign-in as sealed (#2077).
- **Packaged desktop builds refuse `NODE_DEBUG`** (#2155), so a debug environment can't make Node log credentials.

### Known issues
- **Conch screen sharing in iOS 27 Safari still needs a device test** (#2205). Safari on iOS 27 exposes the screen-sharing capability Conch already checks for. See the [Safari `getDisplayMedia()` test report](https://github.com/mdn/browser-compat-data/issues/30654); Conch's own device test is pending.

## [0.1.0-alpha.22] - 2026-11-24

This pre-release updates the server, CLI and desktop together. Reload open browser tabs after upgrading to get the new web client. **Upgrade the desktop app with the server:** a packaged desktop accepts only the server release it was built for, so an alpha.21 desktop refuses an alpha.22 server, and the reverse.

**Back up each server before upgrading from alpha.21.** The database moves from migration 49 to 55. Rolling back to alpha.21 restores the pre-upgrade snapshot. See [Upgrade and rollback](docs/deploy.md#11-upgrading-and-rolling-back).

**Members sign in again to use direct messages.** The DM and private-call routes accept only a credential the person made for themselves (#2042). Credentials from before the upgrade aren't recorded that way, so they're refused there until the member signs in again. Everything else keeps working with them.

**Linux share sound is off by default again** (#1999). In alpha.21 it was on, and it captured the call itself: the other person heard their own voice through a screen share. Until the leak is fixed and the L-S6 echo test (#922) passes, a Linux share is silent unless the desktop is started with `CONCH_LINUX_SHARE_AUDIO=1`. **alpha.21 Linux desktop testers: don't share with sound,** or start the app with `CONCH_LINUX_SHARE_AUDIO=0`.

**Upgrade `conch` together with the server.** Authors can now remove their own messages (#1828). The new tombstone ("This message was removed by its author.") makes an alpha.21 `conch` TUI drop its events connection and reconnect on every author removal, and label the message "removed by a moderator". `conch tail` shows the server's text. History is unaffected.

**Desktop voice enables echo cancellation and noise suppression by default** (#186, #2002). `audio.echo_cancellation = false` in `voice.toml` turns it off. The standalone helper and the TUI keep it off unless the file turns it on. Physical room and speaker validation is pending.

**The Windows installer is in the release** as an unsigned preview (#1991, #1996): `Conch-<version>-unsigned-preview-setup.exe`. Windows SmartScreen may warn on first run. Screen sharing from Windows says it isn't available yet; watching a share works.

### Added
- **Calendar dates in message history** (#2119) and **double-click a voice channel to join** (#2120) in the web and desktop clients.
- **Local direct-message foundations** for signed-in members, with conversation routes, personal events and CLI/TUI commands (#2017–#2019, #2028, #2040). The server adds durable private-call invitation state and the repository adds v4 voice-control schema fixtures (#2029, #2030, #2039). Device ringing, answering, private-call media and helper v4 negotiation are still in development.
- **Voice and share diagnostics** in the dock and an opt-in, redacted desktop diagnostics export with a preview before saving (#2082, #2084, #2088).
- **An author removes their own message** (#1828). There's no time window. People and guests may; agents may not yet. A message carrying an approval or admin-action card stays moderator-only. Removal is soft: copies others already received are not recalled.
- **An operator deletes a message through the AI admin door** (#1967): the approval-gated `remove_message` admin action, so Nick can remove a message from Claude Code.
- **A mute key on the desktop** (#2056): set it in Voice options beside the talk key. It toggles mute in voice, does nothing outside voice, and can only mute, never unmute, while the screen is locked, during suspend or when lock status is unknown.
- **The share says when the computer is too busy to send smoothly** (#2055), from the encoder's CPU limit, instead of silently dropping to about 1 fps. Detail mode now degrades resolution and frame rate together (`balanced`). The desktop log records fixed share and voice diagnostics, so a freeze can be diagnosed.
- **Desktop sounds** (#1924): the optional message and call sounds now play in the desktop app too (`media-src 'self'` only).
- **Install Conch from Chrome on Android** (#1970): the web client has an app manifest and icons, so Chrome offers to install it, and it opens in its own window. It still needs the server; nothing is cached offline. See [Install Conch from Chrome on Android](docs/pwa.md). Testing on a physical device is still pending.
- **Desktop screen share picks resolution and frame rate separately** (#2128).
- **480p and 1440p screen sharing** at 15, 30 or 60 fps, in the browser and the desktop app, when the server serves voice presence v3 (#1661). The client asks the server first and falls back to v2 only when an older server refuses v3. Older clients see these shares as "Source" at the declared frame rate.

### Fixed
- **Reply and Add reaction** are in the message context menu (#2121). Member invites explain which channel the invite grants access to (#2118), and sign-in fields work better with password managers (#2077).
- **Linux Talk Key setup** starts by asking for the desired key or mouse button. Device instructions appear after selection when access is needed. Shift+Tab moves focus without selecting Shift (#2129).
- **Desktop screen-share video** uses separate LiveKit publishing and subscribing connections to avoid a VP8 negotiation collision (#2055). The 20-minute share on physical devices is still to be run.
- **The message box no longer floats above a blank band** in a busy desktop chat (#2133): a pending send or a removed message gave the conversation column a second scrollbar.
- **A message link keeps the linked message in view** when the voice dock settles at the same moment, including links to thread replies (#2158).
- **Rust URL parsing dependency** updated for [RUSTSEC-2026-0592](https://rustsec.org/advisories/RUSTSEC-2026-0592) (#2135).
- **The desktop app sends attachments up to 20 MiB** (#2148), when the server allows that. The server's own limit still defaults to 10 MiB (`--max-upload-bytes`). A server with a lower limit now says the file is too large instead of "Cannot reach the server", and a large upload gets time to finish on a slow link.
- **Private calls: ringing and cancelling again and again hits the repeat limit** (#2112). An unanswered ring counts toward the caller's 3 per 10 minutes toward the same person, however it ended, including when the caller cancels or a block ends it.
- **The desktop app won't start with Node's child-process debugging turned on** (#2105), because that could print the voice helper's credentials. `NODE_V8_COVERAGE` no longer reaches the helper.
- **The desktop's open microphone no longer chatters on room noise** (#2001): it needs 40 ms of sound to open, closes 4 dB lower than it opens, holds 800 ms between words, and fades instead of cutting. Defaults: threshold −34 dBFS (was −40), hang 800 ms (was 400). Mute still cuts at once.
- **Choosing Open microphone during a desktop call is saved,** and choosing push-to-talk with the arrow keys works (#1993).
- **Windows screen share** says why a connection can't be made instead of waiting forever, and Share says it isn't available yet (#1992).
- **Windows polish** (#1994): the invite card comes into view and takes focus only when nothing else has it; "this app" wording in desktop Settings; the window remembers being maximized; the firewall prompts are documented for testers.
- **Windows desktop** (#1978–#1980): `conch://invite/?` links parse; Windows-specific wording; under the desktop strip the lobby takes what's left of the window.
- **MCP image posts** (#1849): one large-request slot per agent and a stricter probe on repeated keys.

### Linux desktop app

- The x86_64 `.deb` remains a technical preview (#1603). See the [Linux desktop tester guide](docs/desktop/linux.md) for package verification.
- The release includes key selection and the existing per-device Linux push-to-talk backend. Global push-to-talk on COSMIC still needs the hardware acceptance run (#1385). Native X11 push-to-talk is tracked in #1388.
- Linux microphone diagnostics for testers who are heard as silence while the app shows Transmitting: [the runbook](docs/desktop/linux-microphone-diagnostics.md) (#2137). The cause is still being investigated.
- Screen-share sound stays off by default (see the note at the top) and is experimental when turned on. The feedback and isolation checks are still pending (#922, #1999). The package's Linux screen share continues to use the desktop portal.

## [0.1.0-alpha.21] - 2026-11-18

This is a pre-1.0 release (`v0.1.0-alpha.21`), with no wire-format changes. After the server upgrade, reload open browser tabs to get the web changes below. The Linux x86_64 `.deb` is still a preview for testers (#1603). The Windows installer is not part of this release: development builds come from CI, pending the hardware run (#903).

**Linux share sound is now on by default** (#1952). Nick decided this on 2026-11-18, after testing a Linux-to-phone share by hand. Start the desktop with `CONCH_LINUX_SHARE_AUDIO=0` to turn it off. Consent per share, the share sound's own mute and the call's exclusion from capture are unchanged. The by-hand L-S6 feedback test (#922) has not run yet.

### Added
- **Picture-in-picture for a watched share** (#1839) and **for a remote camera tile** (#1954). Pop out and Return to stage work by keyboard, where the browser supports it. The floating window gets a layer sized for it. A watch held through a room renewal keeps its tile and its PiP.
- **Message links** (#1833). Copy link and Copy text are in a message's menu. Opening a link loads back to the message, focuses it and highlights it. A reply opens its thread.
- **Markdown lists, headings and a Copy button on code blocks** (#1836). Previews strip the markers. One budget of 500 structural elements per message keeps a huge body from flooding every reader.
- **A "New messages" divider, Jump to first unread, and mark as unread** (#1827).
- **Optional sounds for messages and calls, in the browser** (#1834). They're off by default. On the desktop they wait on a CSP decision (#1924).
- **Windows desktop, ahead of its hardware run** (#903):
  - lock and suspend handling through `powerMonitor`, and the native tray (#1935);
  - invite links, single instance and app identity (#1944);
  - notifications whose click does nothing for a stale profile (#1957);
  - push-to-talk key setup (#777);
  - the call's own process tree refused for application audio (#905);
  - the helper refuses `credential: stored` (#902).

### Fixed
- **A share no longer opens on a viewer's screen without a click** (#1930). When a share ended before presence listed the viewer, the client took it for a renewed room and opened the next share unasked. A watch chosen before the listing still survives a genuine renewal.
- **A tall voice dock no longer squeezes the conversation in windows over 560 px** (#1815). The composer stays whole, and a watched share keeps at least 300 px.
- **The compact stage's layout rule now applies** (#1931). It nested `:has()`, so every browser dropped it.
- **Test reliability:**
  - main's web unit timeouts (#1940);
  - push and share-capture test races (#1928, #1942);
  - the test owner's line framing (#1934);
  - the runs-list locator (#1933);
  - in-flight frames after a revoke (#1962);
  - the companion's track wait (#1958).
- **Console-secret checks:**
  - Chromium's refusal lines are allowed only when the browser's own network log wrote them (#1915).
  - LiveKit's refreshed room tokens are on the watch list (#1948).
  - A failure now says where the line came from (#1955).

## [0.1.0-alpha.20] - 2026-11-17

This is a pre-1.0 release (`v0.1.0-alpha.20`). `VoiceCompanionResponseV1` and `VoiceCompanionAudioV1` gain an optional, additive `channel_id`, with no version bump (#1888). The desktop's use of that id (#1890) and the `channel_id` precondition on the companion and consent routes (#1911) ship together in this release. The new `files.upload` capability and `attach` channel permission are additive too (#1822). New database migrations: none; the database stays at migration 49.

**Operators enabling agent image posts must allow larger MCP requests at their proxy** (#1822): raise nginx's `client_max_body_size` (or the equivalent) for the upload limit in base64 plus 1 MiB. The manual's `15m` example covers the default 10 MiB upload limit; raise both together. Uploads remain denied unless the agent has the manifest grant and channel membership described below.

**Linux share sound is merged but stays OFF unless the desktop is started with `CONCH_LINUX_SHARE_AUDIO=1`** (#1877, #1878). It stays off by default until the by-hand L-S6 check (#922) passes on Nick's machine. The Linux x86_64 `.deb` is still a preview for testers, pending real-device acceptance (#1603), not a supported client. See `docs/desktop/linux.md` for installation and download checks. After the server upgrade, reload open browser tabs to get the changes below.

### Added
- **An agent can post images, under a manifest grant** (#1822). An agent may upload to a channel only when its manifest grants the new capability `files.upload` and the new channel permission `attach` there, and it is a member; without all three the upload is the `403` it always was. Both values are additive in `pkg/schema`, with no version bump, and no existing manifest grants either. Over MCP, `post_message` takes `attachments`: at most 4 items `{name, media_type, data_base64}`, uploaded and posted as one message, all or nothing. Over REST, a granted agent uses `POST /v2/channels/{channel}/files`. An agent may upload only `image/png`, `image/jpeg` and `image/webp`, checked against the file's first bytes, within `--max-upload-bytes` (in total, for one MCP call), and within a budget of 20 files an hour for each agent, set with the new `--agent-uploads-per-hour` (`CONCHD_AGENT_UPLOADS_PER_HOUR`; `0` lets no agent upload). An `/mcp` request that carries images may be larger than 1 MiB (up to the upload limit in base64 plus 1 MiB) for an agent with `files.upload`, and for nobody else; operators must raise their proxy's body limit to match (`client_max_body_size` for nginx; see `docs/manual.md`). An agent still never fetches a file. People's uploads are unchanged. The server handles two `/mcp` requests over 1 MiB at a time and answers one more `503 server_busy` with `Retry-After` before reading it. Taking the grant away also stops the agent attaching files it uploaded while it held it (`invalid_file_attachment`), and refuses an upload that was still arriving.
- **The channel's id in the companion grant and consent answers** (#1888, #1890, #1911). `VoiceCompanionResponseV1` (`POST /v1/channels/{channel}/voice/companion`) and `VoiceCompanionAudioV1` (`PUT …/voice/companion/audio`) carry the id of the channel conchd resolved and checked, never a value supplied by the client. The field is optional and omitted when zero, and published fixtures are unchanged. The desktop now keeps the grant's id, checks presence and consent against it, and uses it for cleanup. All four companion and consent handlers accept an optional `channel_id` precondition and refuse a different channel with `409 channel_mismatch` before making changes; the desktop sends the held id and follows a rename by id.
- **The screen's sound on a Linux desktop share, behind the startup switch** (#1877, #1878). With the switch above, the helper captures other applications' playback streams through PipeWire and publishes the mix as the share's sound. The route excludes Conch's process tree and never captures a sink monitor; the by-hand exclusion check is still pending. The desktop records consent before capture and keeps the choice per profile: the screen's sound or none. Sound has its own mute. The helper and desktop use `conch.voice_control.v3`, defined in alpha.19; v1 and v2 owners, including the TUI, are unchanged. With the switch off there is no sound toggle, consent request or capture.
- **Up in an empty composer edits your last message** (#1905). In the browser, Up selects your newest message in the current channel or thread when it can be edited. An ineligible newest message never falls back to an older one. Escape returns focus to the composer.

### Changed
- **The invite page asks whether you already have an account** (#1899). A visitor who is not signed in first chooses **Sign in** or **Create an account**. The create form has a Back button. The sign-in hint explains that signing in does not use the invite, and names the inviter and channels to ask about.
- **Share quality can be changed while sharing on the desktop** (#1894). The picker stays available during a live share and applies the choice to the capture and sender without ending the publication. If the capture cannot change quality, or the change must wait, the panel says so.
- **The desktop explains an operator's sign-in lifetime** (#1900). After sign-in, a one-time notice says it is kept for this window only and the server ends it after 12 hours or an hour idle. It suggests a member account for everyday use.
- **Development desktop builds can sign in to alpha.19** (#1896). The tested-server list now includes `v0.1.0-alpha.19`; release builds continue to list their own tag.
- **Rust advisory exceptions have recorded reasons** (#1887). Two new `zip` advisories are ignored because its only build-time download path is bypassed by the pinned, hash-checked libwebrtc. The `chrono` exception is an unmaintained notice, not a vulnerability; it comes through LiveKit.

### Fixed
- **A watched share fills the phone's screen in full screen** (#1901). The share and call frames fill the viewport, lift the phone and compact size caps, keep the video's proportions and hide in-frame overlays. Share sound keeps playing. For a wide stream the page tries to lock landscape orientation, tolerates a refusal or missing API, and unlocks on exit. iPhone Safari keeps its video full-screen path. This addresses the Android phone layout report; it is not a claim of a recorded hardware check.
- **A stalled screen capture says so, with Restart share** (#1904). If the capture track stays muted for 3 seconds, the browser or desktop panel says it stopped delivering frames. Restart asks for a fresh pick; it is never automatic, and an unmute clears the notice. The sender uses the requested frame rate rather than pinning a temporary low rate, and avoids needless constraints on a live track. These changes address causes of stalls; they do not establish that every Linux capture freeze is gone.
- **Share sound ends when server presence says the share ended** (#1879). The desktop's main process checks the person's own share every 5 seconds with the companion's client. When it ends, main stops sound capture, withdraws consent and clears the capture record, so a later choice cannot add sound to the ended share.
- **Share sound and companion cleanup follow channel renames by id** (#1882, #1884, #1890, #1911). Presence reads, consent changes and companion removal find the channel's current name by its id when needed. The grant id is available before the first presence read and for unused-grant cleanup. A reused old name cannot redirect these requests to a different channel; the precondition above refuses the mismatch before effects.
- **Voice-control readers refuse an integer written `-0`** (#1912). The Go, Rust and desktop readers of `conch.voice_control` now agree: `-0` is refused, a plain zero accepted, and shared case files pin it.
- **The Windows voice helper's attach write gets its own hello timeout** (#1875). Opening the pipe starts a fresh retry budget, and writing the attach gets a full timeout after the open succeeds, instead of sharing a deadline counted from process start.
- **A reconnect waits for the channel list before notification backfill** (#1906). If channels are still loading, the reconnect stays pending and reconciles once they arrive, rather than skipping notifications until another reconnect.
- **Push enable rolls back if its registration cannot be saved locally** (#1907). The browser reads the saved record back, removes the server registration and unsubscribes on a mismatch, and reports the save failure instead of showing push as enabled.
- **A departed person's voice audio element is removed** (#1908). Cleanup handles the SDK detaching the track before its unsubscribe event, so the element does not stay in the page.
- **Release publishing names the repository explicitly** (#1885). The publish job can create the GitHub release without a checkout; alpha.19 needed publication by hand because it could not infer the repository.
- **Test checks cover more failure paths** (#1874, #1909, #1913, #1914). Voice-helper redaction checks run at trace and inspect raw standard error, push sender assertions wait for the store write, the hanging-provider test proves other wakes continue, and isolation rows cover five of six pending voice and race gates. The remaining `shareEntitled` isolation gate stays open under #1217.

## [0.1.0-alpha.19] - 2026-11-16

This is a pre-1.0 release (`v0.1.0-alpha.19`). It has one new schema version, `conch.voice_control.v3`, which defines the voice helper's commands and state for a share's sound (#1851, signed by Nick). Nothing uses it yet: the helper and the desktop app still speak v1 and v2, and no sound is shared (see "Not shipped yet"). Apart from v3, `pkg/schema` gains only additive values and shapes, and every published fixture is byte-identical:
- the `topic` field (`omitempty`) on `ChannelV0`, `ChannelListingV1` and `ChannelDocV1`, with `MaxChannelTopicLength` (250), `SetChannelTopicRequestV1` and `SetChannelTopicResponseV1` (#1503);
- the `AdminAction` value `set_channel_topic` (#1523);
- the `VoiceControlReason` value `voice_removed`, written on `conch.voice_control.v2` only (#1457);
- the push and notification shapes (#1712, listed under Added);
- an optional `publisher` field, `companion` (the default) or `person`, on `VoiceCompanionAudioRequestV1` and `VoiceCompanionAudioV1` (#1853); no client sends it yet.

The server schema gains three migrations: 47 (the channel topic), 48 (notification preferences) and 49 (push registrations). A binary from before them refuses a database that has them, so rolling back to `alpha.18` restores the pre-upgrade backup (docs/deploy.md step 11; the rollback script does it), and what was written since is forgotten. After the upgrade, an open browser tab offers a reload. **Testers: reload any open tab once** to get the topic and the voice fixes below. Push is off until an operator sets `--push-webpush`, and without it nothing is sent. The preferences and pending-feed routes need no flag and are live on every server.

**This is the first release with the Linux desktop app.** `release.yml` now builds, attests and attaches its x86_64 `.deb` (#1598). It is a preview for testers, not a supported client, until real-device acceptance is recorded (#1603); #754 holds that claim for Nick. Windows, macOS and Android work is not part of this release. See "Desktop app" and "Not shipped yet" at the end.

### Added
- **A notice when Conch is closed** (#1826). With push on (the operator's `--push-webpush`, and the person's own choice), the browser shows one fixed, content-free notice, "New activity in Conch", even when no Conch tab is open. With a tab open, it may show beside the page's own alert. The service worker holds no credential, ignores the push's payload and makes no request. A click opens or focuses Conch, which catches up through its usual backfill. Turning push on mirrors the browser's notification policy and mutes to the server, which is what the sender reads.
- **A channel's topic** (#1503, #1504, #1505, #1506, #1523). A topic is one line of text that says what a channel is for, up to 250 characters. A manager sets it; everyone who can see the channel sees it.
  - **Server** (#1503). `PUT /v1/channels/{id}/topic` is open to an operator or the channel's manager, as rename is. An empty string clears it, and the same string is a no-op. An archived channel accepts it. A change writes a `channel_topic_changed` audit row and reaches the channel's sockets as `conch.channel.v1` and its human members as `channels_changed`. The topic rides wherever the name rides (`GET /v1/channels`, the directory), and a private channel's topic never reaches a non-member.
  - **Browser** (#1504). The topic shows under the name in the conversation header and under each row's name in the channel directory, as plain text. "Set topic" sits in the channel's ⋯ menu beside Rename, for an operator or the channel's manager. It is prefilled, bounded, has Clear, and keeps your text when the server refuses. Other members' tabs update live.
  - **CLI and TUI** (#1505). `conch channels topic <channel> [<text>] [--clear] [--json]` reads, sets or clears a topic. `--clear` with text is a usage error. The `conch channels list` text output is unchanged and `--json` carries `topic`. The TUI's chat title reads `# name · topic` and follows changes. The TUI sets nothing.
  - **An agent reads it** (#1506). MCP's `read_channel` returns `topic` beside the page when the channel has one, and omits it when not. The agent's own read grant applies, so a refused agent gets no topic. The description labels it as descriptive text.
  - **An AI administrator sets it** (#1523). The admin door gains `set_channel_topic` (`manage_channels`, direct, as `rename_channel` is). An agent needs `manage_channels` to use it, and the owner can require an approval for it per agent. `pkg/schema` gains the additive `AdminAction` value `set_channel_topic`. There's no new schema version.
- **Phone push and the notification feed, the server half** (#1116: #1712, #1713, #1714, #1715 and #1717). Five slices land together. There's no phone client yet; the browser's first one is the notice above (#1826).
  - **The wire shapes** (#1712, the first slice; `docs/design/mobile-notifications.md` §9.1). These are additive shapes with no version bump and no published shape changed, approved as D-8 in [the go-ahead on #1116](https://github.com/njdaniel/conch/issues/1116#issuecomment-6784081948).
    - **The wake**, `PushWakeV1` (`conch.push_wake.v1`): a schema name and an opaque registration id, and nothing else, ever.
    - **Registrations**: `PushRegistrationV1` (no target and no preference), `CreatePushRegistrationRequestV1` and `UpdatePushRegistrationRequestV1` (a Web Push endpoint and keys, or a relay provider and token), `ListOwnPushRegistrationsResponseV1`, and the server's `PushConfigV1`. The vocabularies are `PushTransport`, `PushPlatform`, `PushProvider` and `PushRegistrationEndReason`. There are five error codes (`push_not_configured`, `push_transport_unavailable`, `push_endpoint_refused`, `too_many_push_registrations`, `push_registration_not_found`) and two audit actions (`push_registration_created`, `push_registration_ended`).
    - **Preferences and the pending feed**: `NotificationPreferencesV1` and `PutNotificationPreferencesRequestV1` with the `NotificationPolicy` vocabulary (`off`, `mentions`, `all`), and `NotificationSummaryV1` (`conch.notification_summary.v1`) in `ListPendingNotificationsResponseV1`, with the `NotificationKind` vocabulary, which a client tolerates.
    - **One mention rule**: `schema.Mentions` is the browser's rule in Go. Both are tested against one golden table, `pkg/schema/testdata/rules/mentions.json`.
    - `OwnCredentialV1` gains the optional `push`: this sign-in has an active push registration. A sign-in without one encodes as before.
  - **The address guard** (#1717). A new package, `internal/server/push`, makes sure conchd can never reach its own host, a LAN, or cloud metadata and credential services through a registered endpoint.
    - It refuses loopback, unspecified, multicast, reserved and all of link-local (including `169.254.169.254` and `169.254.170.2`), and the IPv4-mapped, NAT64 and 6to4 forms of a refused address.
    - `--push-webpush-allow-private` relaxes only RFC 1918, CGNAT and ULA. Link-local is never relaxed.
    - Every connection resolves and checks the host, then dials one checked address, so it never re-resolves. The client uses no proxy and no keep-alives, never follows a redirect, and has a 2 s timeout.
    - Failures fall into a fixed set of classes, and no error string carries a host or address. It uses the standard library only.
  - **Notification preferences and the pending feed, with no push at all** (#1713, the second slice, the O1 path). `GET` and `PUT /v1/notifications/preferences` read and replace the calling sign-in's preferences (policy `off`, `mentions` or `all`, muted channels, preview, quiet when unreachable). `GET /v1/notifications/pending?after=<id>` answers what is new for the reader now, a page of at most 20 in ascending message id with a `cursor` and `more`.
    - It reads only what the reader may read, from channels they are in now, above their read mark, and examines at most 2,000 such candidates a request, so it says nothing of messages they cannot see.
    - The routes are for people (agents, guests and setup credentials are refused), need no flag and send nothing. Preferences end with their credential, in the same transaction, and have a rate limit (reads 30 a minute, writes 10 every 10 minutes).
    - The server schema gains one table, `notification_preferences` (migration 48).
  - **Push registrations, the server half** (#1714, the third slice). `GET /v1/push/config`, `POST /v1/push/registrations`, `GET /v1/push/registrations/mine`, and `PUT` and `DELETE /v1/push/registrations/{id}` let a phone register an address a later slice can wake.
    - They are for people with a full credential (the config for any signed-in caller), behind the notification rate limits, and off until `--push-webpush` (`CONCHD_PUSH_WEBPUSH=1`) is set, which makes the server's VAPID key in `<data>/push-vapid-key.pem` (back it up with the data directory).
    - Without `--push-webpush-allow-private`, an endpoint must be `https` on port 443 and resolve only to public addresses; with it, private-address endpoints and any port are admitted. Every refusal is one fixed `400 push_endpoint_refused`.
    - The endpoint, keys and token are write-only: never returned, audited or logged. A sign-in holds at most 2 registrations and a person 16.
    - A registration ends, with a `push_registration_ended` audit row and its target cleared, with its credential (revoked, expired or idle, or killed by a restore), after 35 days with no fetch and no update, on a `DELETE`, and, as `stale`, when the VAPID key is lost or replaced. `GET /v1/credentials/mine` shows which sign-ins have push.
    - The server schema gains one table, `push_registrations` (migration 49).
  - **The Web Push sender** (#1715, the fourth slice, the last of the server half). With `--push-webpush`, a new message now makes conchd send one content-free wake, `{"schema":"conch.push_wake.v1","registration":"<id>"}`, encrypted to the phone (RFC 8291 `aes128gcm`, with the standard library only) and signed with the server's VAPID key (RFC 8292), to each registered sign-in that should hear of it. The phone then fetches `GET /v1/notifications/pending`.
    - **Who is woken:** live and full-scope, a human who is an enabled live member who may see the message and did not write it, under the sign-in's `off`, `mentions` (a mention of their current name, or a whisper to them) or `all` policy and its mutes.
    - **Posting never waits on it:** the wake goes to a bounded queue (1,024) and a pool of 4 workers sends.
    - **Limits:** one wake per registration per 30 s unless it fetched, 120 per registration per hour whatever it fetches, a server budget (`--push-max-per-minute`, default 600) of which one person may use an eighth a minute, and a growing backoff (1 minute to 1 hour) for a registration whose endpoint times out or cannot be reached.
    - **Failures:** a `5xx` or `429` is retried twice within a minute; a `404` or `410` ends the registration as `provider_rejected` with one audit row. Every request goes through the address-pinned client of #1717.
    - **Flags:** `--push-vapid-subject` (`mailto:` or `https:`, optional), `--push-max-per-minute` and `--push-expire` (default `24h`, 1 second to 28 days) are new, with `CONCHD_PUSH_*` twins.
    - **Metrics and privacy:** `conch_push_wakes_total` and `conch_push_failures_total` count outcomes and failure classes by fixed labels; no log line, metric or audit row ever holds an endpoint, host, path or key. With push off nothing runs and nothing is sent.
    - The operator section is in `docs/manual.md`. No relay, iOS, approval wakes or socket suppression yet. There's no new dependency.
- **Share quality is chosen when you share** (#1659). "Share screen" still shares at once with the remembered choice. Beside it, a "Share quality" menu offers Auto, 720p, 1080p or Source (up to 4K), at 15, 30 or 60 fps.
  - It works by keyboard alone.
  - Auto is Source when the capture's longest side is 1920 px or less, otherwise 1080p, always at 30 fps.
  - Each choice shows "about N Mbps up (estimate)", and Source at 60 fps shows a 4K60 caution.
  - The default is still 1080p30 when nothing is stored, and the Voice options selects stay.
  - There is no schema or server change.
- **The share readout says what was asked, what is sent, and why** (#1660). The sharer reads "Asked 1080p · 60 fps. Sending: 1920×1080 · 31 fps · 5.8 Mbps · 0.4% lost. Limited by CPU."
  - The loss shows only when the browser reports it.
  - A reason shows only after a shortfall holds 5 s: what you're sharing is smaller than asked, a CPU or bandwidth limit, or "Your browser doesn't say why".
  - A viewer's line gains `· N% lost` and has no reason.
  - These are local stats only, with no schema change.

### Changed
- **The TUI speaks `conch.voice_control.v2` to its voice helper** (#1718).
  - It uses v2 when the helper offers it and v1 otherwise, so a moderator's voice kick reads as "removed from voice; you are still a member and may join again" in the helper status, with no retry or rejoin.
  - The TUI now honours `talk_mode = "open"` from voice.toml (it was push-to-talk before, in every session), shown as "open mic" in the voice strip, and `/voice status` shows the talk mode, the speakers and the protocol.
- **A channel's name and topic changes share a write-rate bound** (#1667). One token bucket per person and channel covers rename and topic: a burst of 5, then one change per 10 s. The excess gets 429 `rate_limited` with `Retry-After`, and writes no audit row. A rename refused as a name clash, and a no-op topic write, also spend a token.
- **The pending feed's database work is bounded** (#1725, #1730). `GET /v1/notifications/pending` now does one indexed seek per channel and merges them, where it used to sort every unread candidate. A first page at 500,000 unread went from about 700 ms to about 19 ms. Its answers are unchanged. Whispers in a reader's own channels that aren't addressed to them are still walked, so the timing grows with their volume; the content, `cursor` and `more` are unaffected.
- **Controls follow the permission the server checks** (#1701). The add-from-another-channel picker, the first-run "make a channel" and the invite panel's "resume in Settings" now follow `manage_channels` or `manage_members`, not the operator role.

### Fixed
- **The voice helper connects to secure (`wss://`) LiveKit** (#1864), for the TUI and the desktop app. Its SDK now enables rustls with the system's certificate roots; certificate and hostname checks are still required.
- **Browser notifications no longer go silent or announce old messages after a reconnect** (#1824). A live message now advances the read cursor, and a later read that hits the page cap delivers what it read. So a busy channel keeps announcing, and a message that arrived while notifications were off isn't announced later.
- **"Tap to hear the channel" stays while any voice is still paused** (#1823). On iOS Safari the tap could disappear as soon as one voice played, leaving an earlier one silent.
- **A voice kick in the desktop app says so** (#1457, desktop app; see "Desktop app").
  - When a moderator removes you from voice, the desktop app shows "voice ended: you were removed from voice" with Join available, where it showed an internal error.
  - `pkg/schema` gains the additive `VoiceControlReason` value `voice_removed`, a reason to fail in `conch.voice_control.v2` only. A v1 session is unchanged and still reports `internal_error`. There's no new schema version.
- **A level meter that won't start no longer ends the voice join** (#1792, #1794). The browser looped on "Voice unavailable; trying again" and the join lasted a second. Now the join keeps the connection and the track.
  - Open microphone stays shut, and says "Open microphone needs the level meter, which this browser would not start, so nothing is sent. Switch to Push to talk." Push to talk is unaffected.
  - The meter's audio context is made and resumed in the Join tap, as iOS needs, and the meter reads silence unless it is running.
  - Neither is confirmed on a real iPhone yet.
- **A browser that holds audio playback back says so** (#1793). A "Tap to hear the channel" button shows while connected, and the tap starts playback. On an iPhone the channel could stay silent after joining. This is not confirmed on a real iPhone yet.
- **In a short window the composer stays on the voice dock,** with no empty band under it (#1813). Wheeling past the end of the messages no longer moves the composer up.
- **Turning `share_screen` off no longer tells the sharer they lost voice** (#1672). While still in the call they read "Your share ended: you're no longer allowed to share in this channel."
- **A browser that reports no limitation isn't counted as short** (#1666). Firefox reports no quality limitation, so a still screen read as short with "Your browser doesn't say why". Now that shows only when the browser reports `other`.
- **A signal-only resume shows Reconnecting** (#1678). The page kept saying "Connected" during one. The 20 s give-up now runs once, even if the resume escalates.
- **A restricted operator sees only what it holds** (#1698). An operator with `manage_channels` off was offered Rename and Set topic, which the server refuses.
- **A notification click opens the channel as it is now** (#1620). After a rename it opened the old name, and after a removal it opened a channel you can't see. A click on a notification already closed opens nothing.
- **Typed letters are never read as a key name in the TUI** (#1156). Fast typing, or a pty, delivers letters in one read, and "up" moved the channel selection, "esc" quit, and "end", "tab", "enter", "home", "pgup" and "down" misfired. Real arrow keys, pastes and Alt chords are unchanged.
- **The voice helper keeps its room close after an explicit leave** (#1685, #1690). The desktop app writes `leave` and closes stdin together; the helper cut the close at 1 s and could drop LiveKit's Leave, so LiveKit kept the person for about 21 s. A leave after a signal keeps the full room step too. An abandoned leave is now logged.
- **A closed tab leaves LiveKit at once** (#1764). Leaving voice now starts the LiveKit disconnect immediately, so a tab closed just after Leave no longer stays listed in the call for about 20 s.
- **Channel topic follow-ups** (#1673). The TUI title keeps its ` › net …` and ` [stale]` markers and cuts the topic to fit. A `--json` topic read prints one channel. An empty topic argument without `--clear` is refused ("the topic text is empty or blank; use --clear to clear the topic").

### Desktop app (Linux `.deb`, a preview attached to this release)
The release attaches one x86_64 `.deb` with the bundled voice helper (#1598, #1634):
- It is built on Ubuntu 24.04, the oldest release it supports, and is attested with the other assets.
- The CI build of the `.deb` on main (and on a manual run) installs, upgrades, removes and purges that package in a clean Ubuntu 24.04 container, with the library and helper checks (#1599, #1652, #1869).

The Linux desktop isn't a supported client yet (#754).
- **Voice failures say why** (#1850). When native voice is unavailable or can't connect, the strip says why. Either the helper's folder can be changed by other users (the log names the folder; the page gets only the cause), or it shows the connection's own error, bounded to 200 printable characters, with tokens, room names and similar values redacted.

  A test runs the real helper against a refused connection and checks the detail (#1861).
- **Native voice connects to secure LiveKit** (#1864): see Fixed. This should fix the "could not connect" Nick saw against the alpha server's TLS LiveKit; it hasn't been confirmed there yet.
- **Screen sharing through the companion** (#1579, #1580, #1581, #1582, #1583, #1632, #1638). Main grants the renderer a screen companion for the voice room it is in. The page shares and watches in the voice strip (the OS picker is the consent; the qualities are in the next bullet), and the capture window is 10 s. A share's claim answer now reaches the page, where every desktop Share failed after the pick. A live test runs the companion against a real conchd and LiveKit.
- **Share quality** (#1772). The desktop share offers 720p30 (the default), 1080p30, 1080p60, Source at 30 and Source at 60, each with its Mbps estimate and the sending readout. Auto is never offered. A stored choice outside the list is 720p30.
- **Settings, tray, lock and notifications** (#1587, #1588, #1589, #1590, #1619, #1593, #1631).
  - Close behaviour and launch at login are settings. Launch at login is re-judged at start-up and removed when its location is no longer safe.
  - The tray is opt-in and shows the voice state with Mute, Deafen, Leave, Show and Quit.
  - Lock and suspend fail closed: notification text is hidden, the share ends and the mic mutes, and suspend leaves voice.
  - Notifications are shown by main, and read only "New message" while the screen is locked.
  - "What works on this desktop" lists nine rows, each Working, Not available here or Unknown.
  - The helper's mute key is off on the desktop (`--no-mute-key`), so a key can't unmute a locked session.
- **Invite links** (#1591, #1592). A pasted invite link, or `conch://invite?server=<origin>&code=<code>`, opens in the desktop app. Nothing is contacted until you pick a profile, and the invite joins only on its own button.
- **Secrets made for someone else** (#1768). Creating an invite, adding a device, two-factor enrolment, the admin sign-in link, the admin script credential and creating a hook failed in the app with "Cannot reach the server". Each now has its own bridge function, and the secret is shown once.
- **The `.deb`** (#1596, #1597, #1599, #1600). `scripts/desktop-deb.sh` builds an x86_64 package with no setuid sandbox, and the release version comes from the tag. A package update under a running app shows "Conch was updated" with a Restart button. `docs/desktop/linux.md` is the install-to-removal guide (#1601).

### Not shipped yet
This release ships no Windows or macOS desktop app and no Android app; the `conch` and `conchd` binaries for `darwin/arm64` are published as before. Nothing here is supported.
- **Windows** (#890, #1309, #938, #904, #1774, #1781, #1779, #1785, #1766, #1762, #1788, #1791, #900, #1801): `conch-voice` compiles for Windows, with a CI job, a named-pipe events endpoint, a configuration layer, WASAPI capture and playback, push-to-talk through Raw Input and the desktop as owner of the helper. An unsigned per-user NSIS installer is built. Two fixes serve the Windows build: no two web modules differ only in case, and a `--user-data-dir` outside the user's profile is refused. The signing decision record (`docs/design/windows-signing.md`, #901) is a proposal for Nick. The Windows build adds Windows-only Rust dependencies (`wasapi`, `winit`, each signed off on #756) and a Windows libwebrtc pin in `scripts/voice-pins.sh`; none is in a Linux or macOS build. An ADR-006 amendment for Windows is recorded as proposed, not accepted.
- **Android** (#1391, #1392, #1756, #1758): a spike with voice wiring and a camera tap, which abandons on a lock, a call or leaving the app during the permission dialog. It stays in `spikes/mobile/android/`.
- **macOS** (#755): a desk-research design and capability matrix. Nothing was built or run on macOS.
- **The screen's sound on a Linux desktop share** (#1552). The design was accepted by Nick on 2026-11-13: the share carries everything the computer plays except the call, captured by the helper (`docs/design/linux-share-audio.md`, #1585). Its groundwork is in this release, but no sound is shared yet:
  - the v3 protocol (#1851);
  - conchd records the consent with `publisher: person`. An owed withdrawal is retried until LiveKit confirms it, and a DELETE of a person's consent writes nothing to LiveKit (#1853, #1859, #1867);
  - the pinned `dmn-audio` capture API (#1852).

  The helper's capture (#1586) and the desktop's toggle (#1854) are still in progress, and stay off in releases until the by-hand feedback test L-S6 passes.

## [0.1.0-alpha.18] - 2026-11-09

This is a pre-1.0 release (`v0.1.0-alpha.18`). There is no new schema version. `pkg/schema` gains the constant `SpoilerFilePrefix` (`SPOILER_`), which is presentation only (#1500). After the upgrade, an open browser tab offers a reload (#1534).

### Added
- **Several screen shares at once, in the browser** (#1509).
  - Every live share is a tile in the call grid, in the order it started, with its quality.
  - Nothing is received until you press Watch. Focus puts a stream on the stage, and each stream has its own volume and mute.
  - A phone watches one stream at a time, with a switcher.
  - The desktop app now reads the same presence, and browsers can watch a share from the desktop app.
- **A compact call workspace** (#1498).
  - Compact docks the call in a strip above the chat, and Expand brings it back. The call carries on while you move between text channels.
  - The call's header names its channel (a button back to it), who is sharing and who is speaking.
- **Spoiler attachments** (#1500).
  - "Mark as spoiler" on a draft hides the file behind a card showing its name, type and size, with Reveal and Download.
  - Only the file's details are fetched automatically. Reveal loads the picture, and Download fetches the file without revealing it.
  - Notifications show the file as "[spoiler] {name}", without the `SPOILER_` prefix. The name itself is not hidden, so don't put a secret in a file name.
- **Member marks** (#1499). Agent, Owner, Operator, Manager, Approver and You are shown the same way on every list, author row and voice roster. Each mark appears only where the server sent that fact to you.
- **A read-only profile card** opens when you select a person's name (#1544). It shows only what that view already holds.
- **Message links show a cue** that they open elsewhere, and their full address on hover (#1545).
- **Preview as member** works in the desktop app (#1540).

### Changed
- **Agents don't moderate voice** (#1546). An agent can't stop someone else's share or camera, whatever it has been granted. A sharer's quality changes are limited to three in three seconds.
- The voice design now says plainly that switching a person's voice off stays a direct action for an AI administrator (#1559). An owner can require an approval for it per agent with `admin.require_approval`.

### Fixed
- The page no longer keeps asking for a hidden or removed agent's manifest (#1562).
- A spoiler file whose name contains ", " no longer shows its `SPOILER_` prefix in replies and notifications, once the file has been seen (#1566).

## [0.1.0-alpha.17] - 2026-11-07

This is a pre-1.0 release (`v0.1.0-alpha.17`). There is one new schema version, `conch.voice_presence.v2`, which Nick signed off on 2026-11-07 (#1483). It is served only when a client asks with `?schema=`, so v1 readers are unchanged. **Testers: reload any open tab once after the upgrade.** From this release on, the browser accepts fields it doesn't know yet, so a later upgrade won't break an open tab (#1534), and it offers a reload when the server is newer.

### Added
- **Screen share sound.** The sharer is told when a share has no sound, and how to share a browser tab with sound. On Chrome and Edge on Mac and Linux, only a tab's sound can be shared. Viewers hear a share as soon as they watch it, and their volume carries over to the next share (#1485).
- **Share quality.** The sharer picks the resolution (720p, 1080p or source) and the frame rate (15, 30 or 60), and the share shows its quality (#1488).
- **Several screen shares at once** in a voice room, up to six (#1508). A moderator stops someone else's stream with `?principal=`. The CLI and TUI name every sharer and gain `conch voice share stop` (#1510), and the voice helper reads v2 presence (#1511). The browser's stream tiles come in a later release (#1509).
- **Preview as member** (#1007): an administrator sees the server as another member sees it, read-only. Available from the server (#1515), the CLI with `conch admin preview` and `--preview-as` (#1518), and the browser (#1517).
- **The call grid shows everyone,** with a "Hide non-video participants" toggle (#1487).
- **The web UI:**
  - appearance presets, accent colours and chat density (#1497);
  - a quick channel switcher, with channel stepping and unread jumps (#1492);
  - favorites and collapsible channel groups (#1493);
  - a Markdown composer with formatting shortcuts and spoilers (#1496).

### Changed
- Push-to-talk in the browser accepts Mouse 4 and Mouse 5 (#1480).
- Voice shows your own username instead of "You" (#1481).
- `voice_share_busy` is no longer answered. A seventh share gets `voice_share_full`, and a bare `DELETE …/voice/share` stops only the caller's own stream.

### Fixed
- `/mcp` accepts the public Host kept by a reverse proxy (#1479). **After upgrading, remove `MCPGODEBUG=disablelocalhostprotection=1` from `/etc/conch/alpha.env` and restart.**
- A hidden status line in the channel-groups editor no longer lengthens the page on long channel lists (#1550).

## [0.1.0-alpha.16] - 2026-11-06

This is a pre-1.0 release (`v0.1.0-alpha.16`): the API and the wire shapes
can still change between alphas. There is no schema version bump: the
moderation shapes (#1398) are additive, and every existing fixture is
byte-identical. Two behaviours change, listed in the upgrade notes below:
push-to-talk now opens on key-down in both voice clients, and cameras are on
by default on a new server.

The headline is push-to-talk that no longer cuts off the first word: both
voice clients now send from the moment the key goes down, where a press used
to wait a round trip for conchd (134 to 174 ms of speech lost with reports
held back 150 ms; now 0 to 24 ms). It also brings the first server-side moderation: the
owner, an operator with `manage_channels` or a channel's manager can remove
someone from voice only, ban them from a channel, or remove a message, which
leaves a tombstone. CLI and browser controls for these come later (M6). The
Linux desktop client's native voice code is also merged, but that client is in
development and not yet supported: see the desktop entry under Added. Upgrade
with `conch-server upgrade v0.1.0-alpha.16` from your workstation, or with
`conch-upgrade.sh` on the droplet (docs/deploy.md step 11).

**Upgrade notes.**

- There are three migrations since `alpha.15`: 44 (the camera default, see
  Changed), 45 (`channel_bans` and `message_removals`, with triggers that
  refuse any update or delete of a removal; no existing row is touched) and
  46, which drops the `open_channels` table (#998, PR #1424). Nothing has
  read it since `alpha.10`, where migration 40 copied it into each channel's
  default mark; the joining settings' `open_channels` field reads that mark
  and is unchanged. A
  binary from before them refuses a database that has them, so rolling back
  to `alpha.15` restores the pre-upgrade backup (docs/deploy.md step 11; the
  rollback script does it), and what was written since is forgotten.
- **Push-to-talk opens on key-down, and the audit can show an unreported
  press** (#970, PR #1430; the browser and `conch-voice`). A press used to
  keep the microphone muted until conchd answered the `started` report, for
  at most 1 s. It now unmutes and queues `started` in the same moment; a
  release still mutes before `stopped`. A refusal (409 `voice_no_session` or
  a 401) still ends the press. There is no server grace: when a report is
  late, the poller may write one `voice_transmit_unreported` row for that
  press, closed `reason=reported`, or `reason=muted` when the release comes
  before any poller pass. Anything that counts audit rows, or expects none
  for a press, should allow for it (`docs/design/conch-voice.md` sections 3
  and 6).
- **Cameras are on by default on a new server; nothing changes on an
  existing one** (#1361). Migration 44 stores the camera off on an existing
  server, so it matches no preset until an owner applies one; the commands
  are in the Changed entry.
- Nothing else changes on upgrade: the voice-only removal, ban and message
  removal routes are new. One approval rule tightens: a banned approver
  cannot decide an approval or count toward its quorum (#1419).

### Added

- **Moderation M1, the signed shapes and storage** (#849, PR #1398; Nick
  signed the shapes off on 2026-11-05). Additive: no version bump. New in
  `pkg/schema`: `ChannelBanV1` and `ListChannelBansResponseV1` (ascending
  `principal_id`, no name stored), `MessageRemovedV1`
  (`conch.message_removed.v1`, the events frame for a removal) and
  `MessageRemovedBody`. `MessageV2` gains an optional `removed`, which
  carries the body with no payload and no `edited_at`; `MessageV1FromV2`
  drops it. The MCP message output gains `removed`; no tool definition
  changes, and the TypeScript types are regenerated. M3 and M4 below add
  the routes.
- **Moderation M2: remove a participant from voice only** (#850, PR #1414).
  `DELETE /v1/channels/{channel}/voice/participants/{principal_id}` closes
  the target's presence sockets for the channel, ends their presence,
  transmit, share and camera in every live room of the channel (nets
  included) and evicts them, and their companion and viewer, from each room.
  Nothing is rotated; membership, credentials and the voice grant are
  unchanged, so they can rejoin at once. Allowed for the owner, an operator
  with `manage_channels` and the channel's manager (204); a member who does
  not manage the channel gets 403, a non-member or unknown channel 404
  `channel_not_found`, an agent 403. An unknown or absent target also gets
  204. A failed room list or eviction is 503 `voice_unavailable`, never 204.
  Audit: `voice_participant_kicked` once per authorized request, and
  `voice_participant_removed reason=moderator_kick` for a real disconnection.
  CLI and TUI parity is not part of this change.
- **Moderation M3: channel bans** (#851, PR #1419; approval-path).
  `GET`, `PUT` and `DELETE /v1/channels/{channel}/bans[/{principal_id}]`. A
  ban removes the member and their net rows in one transaction, and every
  way in (adding a member, guest admission, self-join) refuses a banned
  principal; lifting a ban restores nothing. Owners and operators ban anyone,
  members or not, ahead of time included, and the owner is protected from
  operators. A channel's manager bans only current human members who are not
  operators or approvers, and lifts only their own bans. A non-member, or the
  manager of another channel, gets the unknown-channel 404. Bans work in an
  archived channel. A banned approver cannot decide or count toward quorum.
  AI administrators gain `ban_channel_member` and `unban_channel_member`
  (each waits for an approval) and `list_channel_bans`, under
  `manage_channels`: three additive `AdminAction` values, no version bump.
- **Moderation M4: message removal** (#852, PR #1425; approval-path).
  `DELETE /v2/channels/{channel}/messages/{message_id}`, for the same people
  as M2. The message stays as a tombstone: its body, payload and edit time
  are blanked in every read, `MessageV2.removed` is set, and v0 and v1
  clients get a fixed body. Search leaves it out, its files are 404 (for the
  uploader too), reactions, edits and revisions are refused, and a removed
  thread root takes no new reply (REST and MCP). Live sockets get the
  tombstone and the events socket `MessageRemovedV1`, with no notification;
  a queued notification for it is dropped. Audit: one `message_removed` row,
  IDs only. Removing an approval card leaves the approval pending and
  decidable.
- **`conch-voice managed --transmit-ceiling-secs N`** (#1372, PR #1397),
  whole seconds from 1 to 600. It limits each push-to-talk press to the
  smaller of `audio.max_transmit_secs` and N; open-mode openings keep the
  file limit. `join` has no such flag. It is for the desktop client, which
  passes 30.
- **`conch-voice config set` takes the key device and bindings, and
  `config unset` is new** (#1380, PR #1404). `set` accepts `keys.device`,
  `keys.talk`, `keys.mute` and `keys.deafen` beside the audio keys; `unset`
  removes one of those four keys' line and nothing else. A bad value exits 2
  with one fixed line and nothing echoed.
- **The Linux desktop client's native voice code is merged (Desktop D3, epic
  #771). The client is in development, not released and not a supported
  client:** the by-hand acceptance runs on a real desktop session (#1384,
  #1385) are still open, and Nick records acceptance before any release or
  support claim (epic #754). What is merged:
  - main's voice service on the helper supervisor, the voice IPC and preload
    bridge (which exposes no press, release or transmit name) and the
    one-shot helper runs for devices and config (#1373, #1374, #1378; PRs
    #1405, #1407, #1410);
  - the renderer side: a native-voice platform seam, the voice strip, and
    microphone, speakers and talk-mode options that open on the saved devices
    (#1375, #1376, #1379, #1421; PRs #1406, #1408, #1420, #1431);
  - per-device talk-key setup in main and in the voice options, which lists
    key devices by name without opening any and offers a one-uid, read-only
    udev rule, with a disclosure, for a device the person cannot read (#1381,
    #1382; PRs #1418, #1423);
  - the unpacked desktop build bundles the matching `conch-voice` (#1377, PR
    #1399; the `.deb` and release versioning are #774);
  - a live same-machine test, `make desktop-voice-e2e`, and a CI job
    `desktop-voice-check` for it (#1383, PR #1411). It prints SKIPPED without
    Docker or the Rust toolchain, and fails instead when `CI` is set.
  - password change, set password, guest conversion and operator
    re-authentication through main (#1422, PR #1426): one bridge function,
    the request validated in main before anything is sent, the renderer never
    sees a bearer, and the rotated token replaces the old one without ending
    requests already in flight.
- **`scripts/dev-stack.sh` has a LAN mode** (#1366, PR #1371):
  `CONCH_DEV_LAN=<address>` binds conchd and LiveKit to one of the machine's
  IPv4 addresses, for the phone experiments. It prints a warning that the
  stack is open to the LAN over plain HTTP; loopback stays the default.

### Changed

- **Cameras are on by default for members and operators on a new server, and
  both presets include them** (#1361, amending ADR-015 decisions 2 and 5).
  `personal` is now voice, screen share and camera; `group` gains camera and
  still equals the member defaults. **Upgrade:** nothing changes on an
  existing server. Migration 44 stores the camera off there unless an owner
  had already set it, so such a server matches no preset. A preset sets
  the member column only, and members never exceed operators, so to apply
  one there the owner first turns the operators' camera on
  (`conch admin permissions set --operators on use_camera`), then runs
  `conch admin permissions preset personal|group`; in the other order the
  preset is refused, 409 `permissions_conflict` naming `use_camera`. Turning
  voice off for a column now needs the camera off in the same change, as
  screen share already did (409 `permissions_conflict` otherwise).
- **The README is a front page** (#545, PR #1362): the logo, what Conch is, a
  status table, an architecture sketch and a quickstart.
  The full guide moved, verbatim, to `docs/manual.md`; links to README
  sections now point there.
- **The desktop client re-sends a request that got a 401 for a credential
  just rotated by a password change** (#1046, PR #1428), once and with the
  current token, instead of signing the window out. Never for a write
  carrying a password; a 401 on the current token or on the re-send still
  signs out. Desktop client, in development (see Added).

### Docs

- **ADR-016 (the mobile track) is Accepted, with the phone camera in scope**
  (#1106, PRs #1365 and #1369; Nick, 2026-11-05). The camera works under
  ADR-015 as amended by #1361 and adds no route, field or server rule. A
  phone camera counts as supported per OS and model only from receipts.
  Camera rows M-C1 to M-C10 are in the mobile capability record (#1367, PR
  #1370).

### Tests

- Flakes fixed, tests only: the channel directory Leave focus test (#1412,
  PR #1415) and the channel-refresh empty-list test (#1427, PR #1429).
- The Android spike's gate, lifecycle and camera logic has unit tests (#1390,
  PR #1402; under `spikes/mobile/android`, an experiment, not a feature).
- Agents claim an issue through `ops/issue-claim.sh` before dispatch (#831,
  PR #832); contributor tooling only.

## [0.1.0-alpha.15] - 2026-11-05

This is a pre-1.0 release (`v0.1.0-alpha.15`): the API and the wire shapes
can still change between alphas. There is no schema version bump, and the wire
changes are additive only. Three behaviours do change, listed in the upgrade
notes below: `POST /v1/invites` now refuses everyone, disabling a principal
answers 200 with a body, and `conch-voice` refuses `echo_cancellation = true`.

The headline is AI administrators: an owner can let an agent administer the
server through one audited door, with a person deciding everything that closes
or opens something. It also brings archiving a channel without deleting its
history, a companion's share audio on the holder's consent, a one-step revoke
of what a demoted or disabled operator issued, and a security fix that stops
a client posting the server's own approval payloads. Upgrade with
`conch-server upgrade v0.1.0-alpha.15` from your workstation, or with
`conch-upgrade.sh` on the droplet (docs/deploy.md step 11).

**Upgrade notes.**

- There are three migrations since `alpha.14`: 41 (`channels.archived_at`),
  42 (`issued_by` on credentials and hooks) and 43 (an agent manifest's
  `permissions` and `admin`, and the `admin_actions` table). A binary from
  before them refuses a database that has them, so rolling back to
  `alpha.14` restores the pre-upgrade backup (docs/deploy.md step 11; the
  rollback script does it), and what was written since is forgotten.
- **`POST /v1/invites` answers 409 `invite_kind_retired` to every caller,
  operators included** (#1134). Members have been refused since `alpha.12`.
  Make member links with `POST /v2/invites`, which the CLI, the browser and
  `scripts/dev-stack.sh` already use. Reading, listing, deleting, previewing
  and redeeming existing v1 invites are unchanged.
- **Disabling a principal answers 200 with a body, not 204** (#1024). The
  body is `{}` or lists what the person issued to others. Every client in
  the repository accepts any 2xx; a script that tests for exactly 204 needs
  the same.
- **`conch-voice` refuses `echo_cancellation = true`** in `[audio]` (#566).
  It was read and never acted on, because echo cancellation (#186) is not
  built. Set it to `false` or remove it.
- Agents hold no permission unless an owner grants one, and nothing is
  archived, so nothing else changes on upgrade.

### Added

- AI administrators (#1326, slices #1327 to #1335): an owner can grant an
  agent a subset of the operator permissions and let it administer the server
  through one door. `POST /v1/admin/actions` runs a named action from a closed
  catalog (`GET /v1/admin/actions`) over the existing routes; an action that
  closes or opens something (disabling a member, revoking a credential,
  changing a channel's visibility or the permissions) raises an ordinary
  approval in the agent's approval channel, a person decides it, and the agent
  runs it once with `POST /v1/admin/actions/{id}/run`. MCP gains
  `describe_admin_actions`, `submit_admin_action` and `run_approved_action`
  (capability `admin.act`, 60 an hour by default). Setup is `conch admin
  ai-admin create|list|show|revoke` or, on the host, `conchd ai-admin
  create|revoke`; both print the MCP client entry once. The grant is
  owner-only and holds only through the door: an agent calling an
  administrative REST route directly is refused as before, an agent can never
  decide an approval, and `change_server_settings` and `read_audit_log` are
  never granted unless named. Disabling the agent clears its grant. New
  payload `conch.admin_action.v1`, admin-door error codes, audit actions
  `admin_action_requested|ran|refused`, `admin_grant_changed` and
  `ai_admin_created|revoked`, and additive manifest fields (`permissions`,
  `admin`); no schema version bump. `e2e/dogfood` gains the AI-administrator
  loop. **Upgrade:** agents hold no permission unless an owner grants one;
  nothing changes on upgrade.
- Archive and restore a channel without deleting its history (#844, PR #1295:
  server, schema, CLI and the browser). `PUT /v1/channels/{id}/settings` takes
  `"archived": true|false` (`manage_channels`, audited as
  `channel_settings_changed`). An archived channel keeps its history, members
  and read marks and refuses anything new with 409 `channel_archived`: posts
  (REST, webhook, MCP), edits, reactions, uploads, voice claims, self-join,
  adding members, and invites naming it. Voice in progress ends when it is
  archived. A default channel cannot be archived (409
  `channel_archive_default`). `conch admin channel settings <channel>
  --archive|--restore`; `conch channels list` gains an `archived` column. In
  the browser, archived channels sit in a collapsed "Archived (n)" group, an
  archived channel shows "This channel is archived." where the composer was,
  and Archive and Restore are in the channel menu and the admin console for
  `manage_channels` holders. Additive wire fields (`archived_at`, `archived`)
  and migration 41 (`channels.archived_at`); no schema version bump.
- **Add an AI administrator in the browser** (#1334, PR #1344). Owner-only,
  in the members section: name, approval channel, the grant (the three
  defaults on, the two powerful permissions off under a warning), credential
  days and the entry's form, shown once. The agent card shows its grant and
  has Remove access. An admin-action approval is drawn as text (action,
  target, parameters, and the agent's reason labelled as its own words) with
  **Run it** and **Do not run**, the first browser control that decides an
  approval; the server decides whether the viewer may.
- **A companion's share audio, on the holder's consent** (#898, PR #1317).
  `PUT /v1/channels/{channel}/voice/companion/audio` with `{"scope":
  "application"|"system_excluding_call"}` records the share holder's consent
  and lets their companion publish `screen_share_audio`; `DELETE` takes it
  back. Every way a share ends withdraws the sound, and sound published
  without consent is removed. Audited `voice_share_audio_started|stopped`.
  Additive schema (`VoiceCompanionAudioV1` and its request); no bump.
- **`conch-voice` leaves the session's companion's audio to it** (#934,
  PR #1313). It reads the session's optional `companion_identity` and, by
  default (`--share-audio-owner helper`), subscribes to every remote audio
  track except the companion's; `--share-audio-owner companion` leaves screen
  audio to the companion. The flag is on `join` and `managed` only.
- **Watch a share beside native voice, as `p<id>.view`** (#936, PR #1312).
  When presence puts the person in voice on another device (the helper, the
  TUI or another tab), Watch only asks for the viewer grant instead of a voice
  session and connects with publishing off. The panel hides Use microphone and
  Share and says "Watching beside your voice on another device."
- **The TUI shows your permissions and follows their changes** (#1148,
  PR #1302). The status line shows them after your name where the status
  message and key hints leave room (the full list, else a count), and the help
  overlay lists them all. The TUI re-reads whoami on
  `conch.permissions_changed.v1`, and losing `manage_channels` leaves the
  every-channel directory view.
- **Demoting or disabling an operator lists what they issued, and one call
  revokes it** (#1024, ADR-014 O13, PR #1325; migration 42). Every credential
  and hook now records who issued it (`issued_by`, backfilled from the audit
  rows). Demoting an operator to member
  (`RoleChangeResponseV1.issued_to_others`) and disabling one answer with the
  live credentials and hooks they issued to others.
  `POST /v1/principals/{id}/issued/revoke-all` (owner-only, recent sign-in
  required) revokes all of it, each item as `DELETE /v1/credentials/{id}`
  would, and writes an `issued_revoked_all` row. Additive wire fields; no
  schema version bump.

### Changed

- **New approvals, runs and interventions are refused in an archived channel;
  work already open carries on** (#1296, PR #1297). `request_approval`,
  `POST /v1/approvals`, `POST /v1/sessions/{id}/runs`, MCP `start_run` and
  `POST /v1/runs/{id}/interventions` answer 409 `channel_archived` with
  nothing stored, notified or audited. An approval opened before the archive
  can still be decided, escalates and expires as usual.
- **`POST /v1/invites` is retired for everyone** (#1134, PR #1304); see the
  upgrade notes. The browser's unused v1 `createInvite` is gone.
- **`conch-voice` takes `dmn-audio` on Linux only** (#930, PR #1314). The
  device list reads a neutral table, so off Linux `conch-voice devices`
  prints "not listed: ... no audio backend" and exits cleanly. The rest of a
  Windows build is #1309.
- **`conch-voice` refuses `echo_cancellation = true`** (#566, PR #1354); see
  the upgrade notes.
- **The voice strip's Open button looks like a button** (#647, PR #1359). It
  had no border or fill, so it read as text.

### Fixed

- **Watch only on a fresh page joins plainly when none of the person's voice
  is in the room** (#1340, PR #1350). Presence names the person, not the
  client, so a page could mistake presence a closed page left behind for a live
  voice elsewhere and ask for the viewer, which the server refused with 409
  `voice_no_session`. On that one refusal it now asks once for the person's own
  session as a plain Watch only; nobody is displaced. Every other refusal
  still stops.
- **`go test ./...`, `go vet` and the linter stay out of `desktop/`** (#954,
  PR #1299), as they already did out of `web/`: once `npm ci` had run there,
  they picked up Go source shipped in `desktop/node_modules`. `make go-scope`,
  part of `make check`, guards it.
- **The CLI build's VCS diagnostics look where `go` looks** (#886,
  PR #1347). In a linked worktree nested in a checkout, the diagnostics
  printed after a VCS failure ran git in the wrong repository. The failure
  itself did not reproduce, so #886 stays open.

### Security

- **The server refuses client-posted `conch.approval.v1` and
  `conch.admin_action.v1` message payloads** (#1345, PR #1351). Those two
  payloads are written by the server alone; a client could post one and draw
  a forged approval card. Both message inserts now refuse them before any
  write, so every post route is covered (v0, v1 and v2 posts, nets, whispers,
  replies, webhook ingest and the MCP post, net, whisper and reply tools):
  400 `invalid_request`, nothing stored. The browser already declined to draw
  such a card (#1344).
- **The desktop app keeps a pasted credential in its main process** (#1123,
  PR #1310). After a sign-in with a pasted credential, the page holds only a
  one-time handle (`paste-<32 hex>`), compared in constant time and used once;
  it lapses on a timeout, a sign-out, a changed origin or a new adopt. A raw
  bearer string is refused at the IPC edge.

### Docs

- **Three design proposals, status Proposed, none implemented** (docs only):
  guest names with a Guest badge (#1003, PR #1320), read-only Preview as
  member (#1007, PR #1322) and profile avatars (#974, PR #1323). Merging them
  records the proposals; Nick decides their open points.
- **AI administrators are documented** (#1326, PR #1327, the design and ADR
  amendment; #1335, PR #1346): README has an AI administrators subsection,
  and `docs/design/approval-object.md` section 6b describes the payload and
  the one-shot run.
- **`may_invite` is the person's own brake** (#1182, PR #1298; #1306,
  PR #1308). `docs/design/admin-roles.md` and ADR-014 decision 6 say that no
  link carries a `may_invite` grant, since every member is made with it on.
  Nick asked for the ADR edit on 2026-11-04.

### Tests

- **Docs-only pull requests run a light check** (#1300, PR #1303). A PR whose
  every changed path is under `docs/` or ends in `.md` runs `check` with only
  the invisible-characters check; the classifier is read from main's side of
  the merge, and a failure means a full run.
- **CI moves back to GitHub-hosted runners, with `check` split into parallel
  jobs** (#1305, PR #1315; #1318, PR #1319): `go`, `go-test-server`,
  `go-test`, `rust`, `web` (three shards) and `desktop`, with `check` still
  the required status. One run per pull request, and only the newest pending
  one on main. This reverses the self-hosted runners of `alpha.14` (#1286).
  The Rust jobs free disk and build with line tables only in CI.
- **`voice-check` is bounded against a slow mirror** (#1352, PR #1353;
  PR #1357). The voice build's apt packages come from a cache, each download
  is cut off and resumed, disk is freed only when under 30 GB is free, and the
  job's timeout is 25 minutes.
- **`e2e/isolation` gains rows** for the member a guest became raising and
  deciding an approval (#860, PR #1324, with an ntfy stand-in), and for the
  voice gates #1190 left pending (#1217, PR #1356; run with LiveKit up).
- The committed 20 MB `isolation` binary is removed and `e2e/` build outputs
  are ignored (#1348, PR #1349).
- Test-only fixes: the voice-check frame judgement under CPU load (#1316,
  PR #1321), the web e2e specs 34-message-editing and the voice roster test,
  and a secret-panel unit test (#1048, PR #1307; #633, PR #1358; #1301,
  PR #1311).

## [0.1.0-alpha.14] - 2026-11-04

This is a pre-1.0 release (`v0.1.0-alpha.14`): the API and the wire shapes
can still change between alphas. There is no breaking change in it, and no
wire change: an `alpha.13` client works against it unchanged.

The headline is cameras for groups of up to nine and on phones. It also
brings the client half of hiding members from each other, a round of polish
from the third browser audit, and the camera load-test tool. Upgrade with
`conch-server upgrade v0.1.0-alpha.14` from your workstation, or with
`conch-upgrade.sh` on the droplet (docs/deploy.md step 11).

There is no migration since `alpha.13`, so rolling back to `alpha.13` is a
plain downgrade. **The camera stays off for everyone but owners until an
owner turns it on** (`use_camera`), as in `alpha.13`.

**For operators: the sign-in page folds its operator section** behind
"Operator or script?" (#1042, F24). Open it to paste a credential or to set
up an operator account; it opens by itself when the credential is the only
way in, or after a credential was refused.

### Added

- **Cameras for groups of up to 9, and on a phone** (ADR-015, #973; #1267,
  PR #1274; #1268, PR #1276). Web only; the server and the wire are as in
  `alpha.13`. As before, **camera is off for everyone but owners until turned
  on** (`use_camera`).
  - **The call view holds up to 9 tiles** (it held 4). Every person in voice
    gets a tile while there are 9 or fewer, with their initial and "Camera
    off" when there is no camera; with more, only the cameras get tiles. The
    speaking person's tile has a ring and the word "speaking", and nothing
    reorders. A tile is a button, "Enlarge {name}'s video", with "Back to
    grid" and Full screen, and a camera can sit beside a watched share (the
    share is the main picture and the cameras are a strip, on its right from
    1100 px wide).
  - **The phone rules** (ADR-015 O9, O10, O11). On a narrow window or a
    touch-only device, video is drawn and received only in the Voice view, so
    a phone in Chat receives none; the voice strip stays one row of four, and
    its state button says "Camera on"; the camera and the camera test stop
    when the page is hidden and never restart by themselves; the capture is
    640 x 360 at 24 fps with one smaller layer, asking for the front camera
    first. These are the SDK's presets, not measurements.
- **Who you see, and the authors who left** (#996, PR #1281; the client half
  of hiding members from each other, as ADR-014 narrowed it). When members
  do not hold `see_member_directory`, the member panel says "You see the
  people you share a channel with", in the browser and the TUI's community
  list. Authors who are no longer in the member list are named through
  `GET /v1/channels/{channel}/authors` in the browser's conversation and
  threads and in the TUI history, falling back to `#<id>`; a hidden author
  reads as the server's `hidden-<id>`. The CLI's history lines keep the
  author id, since their format is pinned for scripts.
- **The camera load test** (#1284, PR #1293). `scripts/alpha-loadtest.sh
  --camera-publishers N` (0 to 9) makes each of the first N simulated
  participants claim its camera before it publishes, so a 9-camera
  measurement needs no nine real devices. It refuses to start unless
  members hold `use_camera`, and never changes permissions.

### Changed

- **The third browser audit's polish** (#1042, PR #1292):
  - the phone's Join voice button keeps its words in one column (F17);
  - a touch screen shows no keyboard hints, and the editor says "Save or
    Cancel" there (F18);
  - the invite page's version badge no longer covers its text, and "guest"
    names are "reserved" (F19);
  - the notification hint follows the chosen policy (F20);
  - an unused invite reads Unused, paused ones Paused, with a banner while
    invites are paused; Escape closes the invite panel (F21);
  - the release-delay slider steps 50 ms, and PageUp and PageDown 250 ms
    (F22);
  - the sign-in page folds its operator section (F24, above);
  - every time and date comes from one 24-hour format, an image sent alone
    shows its name once, "Sent" shows only under your newest message,
    Escape closes search, the report review shows a summary, and an address
    naming a channel you cannot see is corrected to the one shown (F26).

### Fixed

- **A hide reaches the readers of the hidden person's messages** (#1282,
  PR #1283). When members are hidden from each other, someone who held a
  hidden person's old messages but shared no channel with them kept seeing
  the old name until a reload. They are now told of the hide, and see
  `hidden-<id>`. The new audience is exactly the people the authors route
  already names that person to.

### Docs

- **The camera is documented** (#1269, Part A; Part B, the by-hand and
  bandwidth checks, is Nick's). README has a Camera section on the pattern
  of Screen share (the routes, errors, cap, idle and rate bound, the
  operator stop that needs `manage_channels` and is stricter than the share
  stop, presence, the audit actions, the browser and phone behaviour, the
  SDK's quality presets, the trust model, guests and a browser table) and
  the CLI's `+camera` and `conch voice camera stop`. `docs/deploy.md` says
  that turning the camera on for members takes two cells, that the voice
  switch withholds it, that both presets leave it off, and what is and is
  not known about bandwidth. The tester guide has a "Your camera" section,
  camera columns in the browser table and lines in the known-limits list.
  `docs/reports/TEMPLATE-camera-bandwidth.md` is the measurement method.
  **No capacity is claimed:** every bitrate is the SDK's preset, and every
  browser but Chromium with a fake camera is untried. The video is
  encrypted on each hop but not end-to-end encrypted, and Conch records
  nothing.

### Tests

- **CI runs its heavy jobs on self-hosted runners** for this repository's
  own branches (#1286, PR #1287; #1288, PR #1289): `check`, `web-e2e`,
  `voice-check` and `isolation-check`, after the hosted runner ran out of
  disk restoring the voice build. A fork's pull request stays on GitHub's
  runners.
- **`web-e2e` runs as two shards**, each with its own server (#1290,
  PR #1291), and its job bound is 30 minutes (PR #1276): about 19 minutes
  became under 10.
- Test-only fixes: the 30-second empty-list test's budget (#1279, PR #1280),
  and the phone camera spec runs in a wide font too, so a font cannot hide a
  clipped strip (PR #1276).

## [0.1.0-alpha.13] - 2026-11-04

This is a pre-1.0 release (`v0.1.0-alpha.13`): the API and the wire shapes
can still change between alphas. There is no breaking change in it.

The headline is webcam video in channel voice rooms (ADR-015): one to one
and small groups, in the browser, with a `use_camera` permission that is off
until an owner turns it on. It also brings a Leave channel item to the
channel menu, an admin console that updates itself, and web clients that
accept permissions and warnings they do not yet know. Upgrade with
`conch-server upgrade v0.1.0-alpha.13` from your workstation, or with
`conch-upgrade.sh` on the droplet (docs/deploy.md step 11).

There is no migration since `alpha.12`, so rolling back to `alpha.12` is a
plain downgrade. The wire changes are additive only, listed after Added, and
an `alpha.12` client ignores them. **Nothing changes for a server that does
not use cameras:** `use_camera` is off for operators and members on upgrade.

### Added

- **Webcam video in channel voice rooms** (ADR-015, #973; #1238, #1239,
  #1240, #1241, #1242, #1243). A person in a channel's voice room can turn
  on a camera, and the others in the room can watch it.
  - **A camera is a permission, `use_camera`, and it is off by default** for
    operators and members. The owner turns it on in Settings, Roles and
    permissions: the operator cell first, then the member cell (a member
    cell cannot be on while the operator cell is off). It needs `use_voice`,
    and the voice switch (`voice_allowed`) also withholds it: there is no
    camera-only switch. Applying a preset leaves the operator cell and turns
    the member cell off (#1240).
  - **One to one and small groups.** A room holds at most nine cameras (the
    tenth claim is refused with 409 `voice_camera_full`), and the browser's
    call view shows up to four tiles, with a "Show video (n)" control, a
    camera picker, a test camera and a mirrored self-view (#1242).
  - **conchd enforces kind and source on every track** (#1241). A video
    track declared as the microphone, an audio track declared as the camera,
    a camera without a claim, and a companion's or viewer's camera are each
    withdrawn and audited once as `voice_camera_unclaimed`; the publisher is
    removed if the track survives. LiveKit itself accepts such tracks, so
    this check is the only thing that stops them. Camera starts and ends are
    audited too (`voice_camera_started`, `voice_camera_stopped`, with the
    reason). The routes are `POST` and `DELETE
    /v1/channels/{channel}/voice/camera`; an operator with `manage_channels`
    stops someone's camera with `DELETE ...?principal=`. A claim that
    publishes nothing for 15 seconds ends as `idle`.
  - **A camera ends before the route answers** when its permission is
    withdrawn: the permissions PUT, the voice switch, a role change, losing
    the channel, disabling a person, revoking a credential and a room
    rotation all end it (#1241). Stopping a camera never drops a screen
    share, and the reverse.
  - **The browser asks for the camera only from the Camera button** (#1242).
    Joining voice, unmuting and sharing the screen never prompt for it, and
    leaving or signing out stops the capture. A denied camera leaves voice
    and chat working.
  - **The CLI** (#1243): `conch voice status` marks a person with a camera
    with `+camera` on the state field (`quiet+camera`, `talking+camera`),
    and `conch voice camera stop <channel> <person>` is the operator stop.
    Lines for people without a camera are unchanged.
  - **A new `Permissions-Policy`** (#1242): `camera=(self)` on `/app/`, and
    deny-all (`camera=(), microphone=(), display-capture=()`) on every other
    answer, the metrics listener included.
- **Leave channel in the channel ⋯ menu** (#1095, PR #1263), for members of
  the channel (not guests). A public channel is left at once; a private one
  asks first, since it cannot be found again. A refusal, such as the last
  member of a private channel, is said under the row.

**Wire changes since `alpha.12`, all additive; no version bump.**
- `use_camera`, the twelfth value of the `Permission` catalog (#1238). Off
  for operators and members, requires `use_voice`, not operator-only. Every
  other default is unchanged.
- `camera` on `VoiceParticipant` (it needs `can_publish`) and `camera_ended`
  on `VoicePresenceV1`, with the closed `VoiceCameraEndReason` vocabulary
  (the same six values as the share's) (#1238).
- `VoiceCameraV1`, the camera route's answer, and its parameters
  `started_at` and `principal` (#1238, #1241).
- Three error codes: `voice_camera_full`, `voice_camera_stale` and
  `voice_camera_rate_limited` (#1238).
- On the TypeScript side, eight open vocabularies are now client-tolerant
  (`Permission`, `PermissionRole`, `PermissionPreset`, `PermissionsWarning`,
  `IssuedKind`, `JoinWarning`, `InviteKindV2`, `DirectoryScope`); the other
  57 stay strict (#1051). No fixture changed.

### Changed

- **Older web clients accept permissions and warnings they do not yet know**
  (#1051, PR #1253). Before, a page that met a new permission (such as
  `use_camera`) in a response refused the whole answer. Now it keeps the
  value: the console shows an unknown preset, warning or issued kind by its
  name, and Revoke is disabled for an unknown issued kind so it is never
  sent to a hook route. Unions, states, roles and the voice protocol stay
  strict.
- **The admin Members and Channels sections update themselves** (#1226,
  PR #1237), when the server says the directory changed. Members loses its
  Refresh button. An open panel and its focus survive the re-read.
- **The roadmap moves webcam video into the private alpha** (PR #1260, with
  Nick's sign-off of 2026-11-03). Docs only.

### Fixed

- **A screen-share revocation waits for a retiring room's withdrawal**
  (#1265, PR #1272). When a share's permission was withdrawn while a room
  rotation was still withdrawing that share, the route could answer before
  the share had ended. It now waits, as a camera's revocation already did
  (#1241). The race predates cameras.
- **A camera start follows a newer camera choice** (#1266, PR #1275). If the
  camera chosen while starting could not be had and the person had already
  chosen another, the start ended instead of moving to the newer choice.
  Now it follows the newer choice, and a choice changed back to a camera it
  had already tried still publishes a live picture.

### Docs

- **The tester guide and README say the browser starts in the open
  microphone** (#1261, PR #1262), name the "Open mic" toggle and say the
  choice is kept. Docs only.
- **The docs describe the community model as it ships** (#997, PR #1270).
  README, `docs/deploy.md` and the tester guide cover member links, the
  sign-in-only front page and `open_signup`, default channels with their
  history, Browse channels, the member directory, voice on by default, and
  no guests for now. The older private-alpha design notes say that ADR-013
  supersedes them.
- **README and `docs/deploy.md` give the camera policy and the twelfth
  permission** (PR #1273, refs #1269): `Permissions-Policy` is
  `camera=(self)` on `/app/`, and `use_camera` is listed with the other
  permissions, off for operators and members.

### Tests

- Test-only and flake fixes, with no change to behaviour: the e2e Docker
  probe retries a call that times out (#1251), the Channels and Members
  section tests wait for settled work instead of 30 ms (#1255), and the
  mode-toggle helper in the phone voice strip spec presses again until the
  mode takes (#1244, PR #1254).
- New coverage for the camera: an approval full-chain test that turns
  `use_camera` on and off while an approval is open (#1240), the pinned
  LiveKit permission requests of every publish-permission write (#1239), and
  `e2e/voice` and `e2e/isolation` rows for the camera (#1241).
- **The community newcomer scenario runs end to end** (#989, PR #1271), in
  a new CI job, `community-check` (`go run ./e2e/community`), on every pull
  request and push to `main`. The owner makes a member link; a newcomer
  redeems it, reads `#general`'s history, finds and joins a channel made
  public, and joins its voice. Her voice is switched off and back on, the
  closed link stops working, and the server admits no guest. It runs
  against a real conchd and the pinned LiveKit, through the API and media
  control, not the browser.

## [0.1.0-alpha.12] - 2026-11-03

This is a pre-1.0 release (`v0.1.0-alpha.12`): the API and the wire shapes
can still change between alphas. **One breaking change: members can no longer
use `POST /v1/invites`** (#990). Read the upgrade notice before upgrading.

This finishes the community model for people who are not operators. A server
can hide its members from each other, and the web app, the TUI and the CLI
all learn the community: a channel directory, a people pane, member links and
joining, an admin console with Roles and permissions, Members and Channels
sections, and a sign-in-only front page. Operators can list and revoke hooks
from the CLI and disable a link's joiners from the web, and adding someone to
a channel by id can never take away a member's right to decide approvals.
Upgrade with `conch-server upgrade v0.1.0-alpha.12` from your workstation, or
with `conch-upgrade.sh` on the droplet (docs/deploy.md step 11).

There is no migration since `alpha.11`, so rolling back to `alpha.11` is a
plain downgrade. The wire changes are additive only, listed after Added, and
an `alpha.11` client ignores them. Behaviour does change: read the upgrade
notice below, and Changed.

**Upgrade notice.**
- **A private server should apply the `personal` preset first.** Hiding
  members (#988) works through the member cell of `see_member_directory`,
  which the `group` defaults leave on. See "Upgrade notice: roles and
  permissions (ADR-014)" at the end of this section.
- **Members can no longer use the v1 invite route.** `POST /v1/invites`
  answers a caller without `manage_members` with 409 `invite_kind_retired`
  (#990). Scripts that make invites as a member must use `POST /v2/invites`
  (`conch admin invite create` already does).

### Added

- **Hide members from each other** (#988, community model I14a). Switching
  the member cell of `see_member_directory` off, through `PUT /v1/permissions`
  or the `personal` preset, makes the directory show a member only the people
  they share a channel with, themselves, and those they invited. Operators
  always see everyone. Adding someone to a channel, and reading a channel's
  authors, answer the same 404 `principal_not_found` for a person you may not
  know as for one who does not exist.
  - `GET /v1/channels/{channel}/authors?ids=` names the authors of messages
    in a channel the caller is in, for up to 100 ids, and only those the
    caller may see.
  - The events socket sends `conch.directory_changed.v1` (a frame with no
    fields) to whoever may know the person who changed: when someone is
    created, renamed, disabled, enabled, hidden or given a new role, and when
    the permission is switched. Frames are coalesced.
- **The web app follows the community** (#991, #993). A channel directory
  lists public channels and your private ones, with a lock, and a member
  joins or leaves from it (leaving a private channel asks first). Members
  create channels as `create_public_channels` and `create_private_channels`
  allow. A people panel lists who you may know. It, the channel's member list
  and the add-people picker refresh on `conch.directory_changed.v1`, so the
  Refresh button is gone.
- **Member links and a sign-in-only front page in the web app** (#990). The
  front page offers Sign in, and "Create an account" only while open sign-up
  is on; otherwise it says "This server is invite-only" and never offers a
  guest visit. Every member has an Invite people panel: make a member link
  with an optional expiry and use limit, see your own links with their uses
  and joiners, and close them. "Never expires" shows only to holders of
  `manage_members`, and the panel says so when an operator has turned your
  invite brake off. A link opens a landing page that previews and redeems it
  through the v2 routes.
- **The web admin console grows three sections.**
  - Roles and permissions (#1019): the permissions matrix, with locked cells
    explained, the presets with what each changes, and the warnings.
  - Channels (#1021), for holders of `manage_channels`: every channel with
    its lock, default mark, member count and who manages it, and a menu to
    add a person, rename, make private or public, make or stop being a
    default channel, grant or remove managing, and remove a person.
  - Members (#1020): the member list and a person menu that offers only the
    actions the viewer may take on that person (nobody but an owner acts on
    an owner, no sign-in link for an operator, owner or agent, and so on).
  - "Disable joiners of link N" on each Invites row that has joiners, for
    holders of `manage_members`: it counts first, asks, then disables (#1228).
- **The CLI learns the community model** (#994, #1228).
  - `conch channels list|join|leave|create` (`list --all` for operators,
    `create --private`).
  - `conch admin invite create|list|joiners|close` work on member links, with
    `--expires`, `--uses`, `--never-expires` and `--credential-days`. The old
    flags (`--open`, `--personal`, `--channel`, `--voice`, `--may-invite`,
    `--join-as`, `--max-uses`) still parse, then fail with a line naming what
    replaces them.
  - `conch admin channel settings <channel> [--public|--private]
    [--default on|off]`, `conch admin principal voice <id> on|off`, and
    `conch admin directory members`.
  - `conch admin join set --open-signup on|off --link-expiry`, and a
    `status` that shows open sign-up, the default channels and
    `no_default_channel`.
  - `conch admin hook list` and `conch admin hook revoke <id>`. The list shows
    each hook's id, state, channel, maker and label, and never a token.
  - Refusals print the CLI's own words by error code, never the server's
    text, and a 429 shows its wait.
- **The TUI learns the community model** (#995, #1199). `ctrl+d` or
  `/channels` opens the channel directory (join, leave, create), `ctrl+p` or
  `/people` the community pane, and `v` on a person's row, for operators,
  switches their voice. Holders of `manage_channels` press `a` in the
  directory for the every-channel view with member counts.
- **Add a person to a channel by id, without ever changing an existing
  member** (#1206). `POST /v1/channels/{channel}/members` now takes `id` as
  well as `name` (exactly one), and an operator may send `can_decide` for a
  new member. Someone already in the channel is left exactly as they are
  and the answer is 200 with their membership, so an add can never take a
  right to decide approvals away, as `PUT .../members/{id}` with
  `can_decide: false` does. A channel manager sending `can_decide` is
  refused with 403, as on the PUT. The web console's "Add to a channel" uses
  it and no longer reads the members first (#1227).
- **The web sidebar names who is in each channel's voice** (#1103). Under
  each channel, up to 5 people in its voice room are named, then "+M more";
  you are "You", and someone the page cannot name is "Member N". A name only
  opens the channel; it never joins voice. Phone rows are 44 px. The ids come
  from `conch.voice_occupancy.v1` (below), and the page names them from the
  channel's member list, so it shows only people the viewer may already know.

**Wire changes since `alpha.11`, all additive.**
- `managers` on the `?scope=all` channel listing (`ChannelListingV1`, #1202):
  the people who manage that channel, sent only to holders of
  `manage_channels` and omitted from the member view.
- `id` and `can_decide` on `AddChannelMemberRequestV1` (#1206); `name` becomes
  optional. The old request is byte-identical.
- `principal_ids` on `VoiceChannelOccupancy` in `conch.voice_occupancy.v1`
  (#1103): the distinct people in the channel-wide room, ascending, `[]` for
  nobody, always sent by conchd. Ids only, no names. A client that does not
  know it ignores it, and the published fixture (no ids) stays valid.
- The route `GET /v1/channels/{channel}/authors` and the
  `conch.directory_changed.v1` events frame (#988); their shapes were
  already in `pkg/schema`.
- None from the CLI and TUI size caps (#1198, #1203) or the exported page
  maxima (#1221).

### Changed

- **The browser joins voice with the open microphone** (#1244), where it
  started in push to talk. The person's choice is kept per browser, and an
  "Open mic" toggle beside the talk control switches it in one tap, on the
  desktop voice bar and on the phone strip.
- **`POST /v1/invites` is for operators who manage members only** (#990).
  A caller without `manage_members` now gets 409 `invite_kind_retired`:
  members make member links with `POST /v2/invites`. An operator holding
  `manage_members` keeps v1 until #1134 retires it.
- **The last person in a private channel can no longer leave while only
  non-members remain** (#1150). An agent, a disabled or hidden person or a
  visiting guest no longer counts as someone left to run it. Public channels
  are unchanged.
- **A disabled person is not listed as a manager** (#1210), in the
  `?scope=all` listing or a channel's members, until they are enabled again.
  It is display only: who may manage is decided as before.
- **Web: a rename refused with `channel_exists` reads "That name is taken"**,
  never hinting that the name belongs to a private channel you cannot see
  (#1195).
- **The web app no longer offers a guest visit or the per-channel invite
  tick**, and no longer calls the old `POST /v0/channels` (#990, #991).

### Security

- **Demoting an operator closes the member links a member could not hold**
  (#1165). It happens in the same transaction, with an `invite_closed` row
  each: every member link when their `may_invite` brake is off, and the
  never-expiring ones when it is on. Before, links made under the role
  survived a demotion with the brake off, and turning the brake on later
  brought back links a member could never make. `invite_closed` for a member
  link now says `link=member`.
- **The CLI and TUI cap the response body of every list read** against a
  hostile server: the community lists (#1198), and the rest, including
  messages, reports, runs, activity, interventions, nets and credentials
  (#1203). The thread loop also stops at the page limit.
- A guard test lists every store function that reads principals and fails on
  one that bypasses the "may know" predicate, so hidden members stay hidden
  as routes are added (#988).

### Docs

- **Docs for running a personal or a group server** (#1023, ADR-014).
  `docs/deploy.md` has a new part, "Running a personal or a group server",
  with the console path first and the `conch admin` command after for the
  roles and the owner mark, the preset (what each changes), member links and
  the invite brake, channel privacy and default channels, hiding members, and
  what an operator can and cannot see. README gains an administration
  paragraph. Docs only: no code, wire or migration change.

### Tests

- Test-only and flake fixes, with no change to behaviour: a channel-refresh
  test race (#1185), a notifications test (#1180), the voice binary,
  slow-server and leave tests (#1141), voice tests that left clients running
  (#1157), the e2e wait for the post-restart message (#1156), a leave-sockets
  test (#1207), the phone navigation and voice strip specs (#1214, #1232), and
  two web unit tests (#1002, #1235).
- The isolation e2e gains a restricted row for every permission gate, a
  personal-preset phase and the hide-members rows (#1017, #1190), and the
  schema exports the message, run and report page maxima that the server and
  the client share (#1221).

### Upgrade notice: roles and permissions (ADR-014)

For anyone who runs a personal server, or moves one across `alpha.8` to
`alpha.10`.

- **The migration changes nothing.** Migration 39 (`alpha.8`) adds the
  `role_permissions` table, empty, so every permission reads as its default
  and behaviour is the same until an owner changes a cell.
- **Apply `personal` once, before members can see each other.** The member
  directory (`alpha.10`, #983) shows every member to every member by default.
  On a personal server, apply the preset (`conch admin permissions preset
  personal`, or the setup card in Settings → Server) before the release with
  the directory reaches it. A server already on `alpha.10` or later that never
  applied it is showing its members to each other now: apply it now. This release (`alpha.12`)
  also draws the directory in the web client (Community
  members, Browse channels), so a personal server upgrading to it must have
  applied the preset first. Browse channels lists every public channel to
  members; the preset doesn't turn that off.
- **Rolling back forgets a preset.** A binary from before `alpha.8` refuses a
  database that has migration 39, so rolling back restores the pre-upgrade
  backup (docs/deploy.md step 11; the rollback script does it), and a preset
  applied since the upgrade goes with it.
- **Owners skip brakes.** A voice or member-link switch stored on an owner
  no longer counts: an owner whose voice or link-making was switched off has
  them again.
- **Open sign-up members can make links.** Members who join through open
  sign-up hold the member-link switch, so, while members hold
  `make_member_links`, they can make member links straight away, and they
  keep that after open sign-up is switched off. Close their links or remove
  the people a link brought in (ADR-013 decision 5).
- **Members who made links see the people who joined through them**
  (#988). With the directory off, a member sees themself, the people in
  their channels and the people who joined through a link they made. That
  is recorded at join and never cleared, so on a server that ran the
  defaults first it stays after link-making is switched off; `conch admin
  principal list` shows "invited by" to find them. The
  server now sends the `default_channel_exposes_members` warning when
  members lack the directory and a default channel exists. Before this
  release it didn't, so check for default channels yourself on a server
  that runs an earlier one.
- **The preset leaves the channel directory on.** There is no permission
  for it: on a personal server a member's **Browse channels** still lists
  every public channel, and any member may join one. Keep a personal
  server's channels private.

## [0.1.0-alpha.11] - 2026-11-02

This finishes the joining side of the one-community model: open sign-up and
member links both make a full member in the default channels, and members
find, join and leave public channels themselves. Private channels now show a
lock, and operators make a channel public or private from its menu. The web
app has an admin console (Server, and Reports), agents can reply in threads
over MCP, and a member's re-authentication no longer carries over a
promotion. Upgrade with `conch-server upgrade v0.1.0-alpha.11` from your
workstation, or with `conch-upgrade.sh` on the droplet (docs/deploy.md
step 11).

There is no migration and no wire change since `alpha.10`, so rolling back to
`alpha.10` is a plain downgrade. Behaviour does change: see Changed.

### Added

- **The channel directory; members join and leave channels themselves**
  (#982, community model I3b).
  - `GET /v1/directory/channels` lists every public channel and the private
    channels the caller is in, each with `joined`, `default`, `visibility`
    and (when joined) `manages`, and no member counts or names.
    `?scope=all` lists every channel with its `members` count, for holders
    of `manage_channels` only. Agents and guests are refused.
  - `POST /v1/channels/{channel}/join` joins a public channel, as a member
    who does not decide its approvals and with its whole history. Joining a
    channel you are in returns your membership unchanged. A private channel
    you are not in answers the same 404 as one that does not exist. Agents
    and guests get 403 `channel_not_joinable`.
  - `POST /v1/channels/{channel}/leave` leaves any channel you are in, and a
    manager's grant goes with it. The last member of a private channel may
    not leave it (409 `channel_last_member`). A decider who leaves takes
    their decisions with them: pending approvals count only the deciders
    who remain.

- **Private channels show a lock, and operators change it from the
  channel's menu** (#1183). A private channel's row shows a lock in place of
  `#`, live as it changes, and screen readers hear "private channel". A
  holder of `manage_channels` gets "Make private" or "Make public" in the
  channel's ⋯ menu, which asks first, and "Make default channel" or "Stop
  being a default channel". A default channel must be public, so each offers
  the other only once that holds, with the reason shown.
- **The web admin console** (#1018). Operators and the owner get a Server
  administration area in Settings: the server's name, a setup card on a new
  server (Personal, Group, or decide later) that shows what a preset changes
  before applying it, the permissions summary and warnings, and the joining
  settings with every member link. Members see one line saying who
  administers the server. It follows permission changes live.
- **Agents reply in threads over MCP** (#1171). `post_message` takes
  `thread_root_id` and follows the REST rules, and `read_channel` and
  `post_message` now carry `thread_root_id` and `guest_author`, which MCP used
  to drop.

### Changed

- **Open sign-up makes a full member, and the bare address never admits a
  guest** (#987, ADR-013). The joining settings stay on
  `GET/PUT /v1/join/settings`, with one switch, `open_signup`, in place of the
  four joining modes.
  - While open sign-up is on, `POST /v1/join/account` makes the member a
    member link makes: the default channels with the whole of their history
    (no history bound), no right to decide approvals, voice on, and the
    right to make member links on. Before, such an account started with a
    history bound in each channel and no right to invite. `joining_paused`
    still pauses it, and turning it on needs at least one default channel.
  - `open_channels` now refuses a private channel with
    `409 channel_settings_conflict`, where it used to make the channel public.
    Make a channel public first with `PUT /v1/channels/{id}/settings`.
  - `join_voice: false` is refused with `409 join_policy_conflict`: every
    member may use voice. `conch admin join set --voice off` gets that answer.
  - `POST /v1/join/guest` always answers `403 guests_disabled`, and
    `GET /v1/join` never offers a guest and always offers voice. Guests, when
    they return, come through guest links (#1004).
  - The settings answer carries `default_channels` and warns
    `no_default_channel` when no channel is a default channel.
- **Redeeming a link makes a full member** (#986, ADR-013).
  `POST /v2/invites/redeem` with a member link lands the joiner in the
  default channels as they are at that moment (none is fine), or in the
  link's landing channels, with the whole history, no right to decide
  approvals, voice on and the right to make member links on.
  - An invite made before the upgrade still lands in its own channels its
    maker still stands behind, and now also in the default channels. One with
    none of its own channels left is still refused.
  - Every joiner has voice and may make member links, whatever the invite
    said: both are switches an operator turns off for one person
    (`PUT /v1/principals/{id}/voice-permission`, `.../invite-permission`).
    Before, an invite could withhold voice, and only an operator's invite
    could pass on the right to invite.
  - For old clients, `GET /v1/invites` and `POST /v1/invites/preview` show a
    member link as an `open` invite into the default channels as they are
    now, with voice, no right to invite passed on, joining as an account, and
    its expiry (or the never-expires sentinel).
  - For an invite made before the upgrade, `GET /v1/invites` still shows the
    voice and right to invite it was made with, and its list and preview show
    only its own channels, not the default channels its joiner now also
    lands in. Redemption follows the rules above, not those fields.
  - Such an invite keeps today's rules for its own channels, including one
    made private since: it still lands its joiner there while its maker stands
    behind it (an operator holding `manage_channels`, or a member still in the
    channel), until it expires or an operator closes it.

- **Web: the message log is one Tab stop** (#1040). Arrow keys move between
  messages and Home and End go to the first and last, and Tab walks only the
  chosen message's controls. Controls are named by author and time ("Reply
  to ada's message, 21:38"), never by message id.

### Fixed

- **No request the page knows will fail** (#1084). Changing your password
  while staying signed in no longer sends a stale `whoami` or failing events
  sockets, and losing a channel while in its voice no longer asks for its
  presence. The console stays clean.

### Security

- Any role change (a promotion, a demotion, an owner-mark change) now clears every recent-auth proof of that person, so a member's password-only re-authentication no longer satisfies an operator route that needs password and code (#1054). Their sessions stand; they re-authenticate on the next sensitive action. The `principal_role_changed` audit row gains `proofs_cleared=N`.

### Docs

- The principal review of 2026-11-02 (P2 to alpha.10) is in
  `docs/reports/2026-11-02-principal-review.md`.
- A test fix, with no change to behaviour: the phone voice strip spec
  (#1163).

## [0.1.0-alpha.10] - 2026-11-02

This is the move to one community (ADR-013): member permissions, members
making channels, member links, the member directory, the desktop app's saved
server profiles, server allowlist and safer links and clipboard, and web
polish (member and channel actions in ⋯ menus, and more). Upgrade with
`conch-server upgrade v0.1.0-alpha.10` from your workstation, or with
`conch-upgrade.sh` on the droplet (docs/deploy.md step 11).

Unlike `alpha.9`, this release has a migration (migration 40, issue #979).
Rolling back is the previous binary plus the pre-upgrade backup, not a plain
downgrade. See the upgrade notice below.

### Upgrade notice: one community (issue #979)

The first start on this version converts the server to the community model
(ADR-013), in one migration that runs before the server takes traffic. Take
the usual backup first (docs/deploy.md does).

- **Channels.** Every channel that was open to the bare address becomes a
  public **default** channel, which new members start in. Every other
  channel stays **private**, with exactly its current members.
- **Making a channel public or private.** An operator holding
  `manage_channels` sets a channel's visibility and its default mark with
  `PUT /v1/channels/{id}/settings` (#981; see Added). Listing a channel among
  the joining settings' open channels still makes it public **and** a
  default channel, and the audit row says `visibility=private->public`.
  Taking it off that list makes it no longer a default but leaves it public;
  the settings route is how to make it private again.
- **Making a channel.** Any member can now make a public or private channel
  with `POST /v1/channels` and is its manager (#981; see Added).
  `POST /v0/channels` stays operator-only and makes a private channel.
- **Members.** Every member, a disabled account included, is added to every
  default channel, with no right to decide approvals. Anyone already in a
  channel keeps the rights they had there.
- **History bounds are cleared.** A member who could see a channel's
  messages only from when they joined now sees its whole history. The old
  bounds are kept in the database (`legacy_history_bounds`) and nothing
  reads them. Until open sign-up's change (#987) ships, someone who joins
  through the bare address afterwards still starts with a bound from when
  they joined.
- **Voice and making invite links are on for every member.** Every member
  can now make member links (`POST /v2/invites`, issue #985), which land the
  newcomer in the default channels and grant nothing else. An operator
  switches the right off for one person with
  `PUT /v1/principals/{id}/invite-permission`, which also closes that
  person's open links.
- **Member links.** Make one with `POST /v2/invites`, and read it with
  `GET /v2/invites`, `POST /v2/invites/preview` and
  `GET /v2/invites/{id}/joiners`. `POST /v1/invites` is unchanged for now: the
  browser and `conch admin invite create` still use it until they move to
  member links (#990, #994), and a later release retires it (#1134). Invites
  made before the upgrade keep working, and are listed, previewed and closed
  as before.
- **`--invite-allowance` now counts member links.** The number of open member
  links and personal invites together that one person may hold (default 5, an
  uncapped link counts as open; operators have no limit).
  A link that names no expiry lasts 7 days, and only an operator can make one
  that never expires.
- **Joining.** The bare address now either makes accounts (open sign-up on,
  where it admitted accounts before) or admits nobody. It no longer admits
  guests. Voice for new accounts is always on.
- **Guests.** Guests were switched off by #1005. The migration ends any guest
  visit still active and closes every invite that could admit a guest, each
  audited. The guest records themselves are kept.
- **Rollback** is the previous binary plus the backup taken before the
  upgrade: the previous binary refuses the converted database.

The server log reports what the migration found and what it changed, and the
audit trail has one `community_migrated` row with the counts.

### Added

- **Members make channels; operators set a channel's visibility and default
  mark** (#981, community model I3a).
  - `POST /v1/channels` (`{name, visibility}`) lets any member make a public
    or private channel, under the `create_public_channels` and
    `create_private_channels` permissions. The creator is its only member
    and its manager, and decides its approvals. Agents and guests are
    refused.
  - Every name collision answers the same 409 `channel_exists`. A member
    without `manage_channels` may make 10 channels and try 30 times a day
    (429 with `Retry-After`), and each refused try is audited
    `channel_create_refused` without the name.
  - `PUT /v1/channels/{id}/settings` (`{visibility?, default?}`) is for
    operators holding `manage_channels`. A default channel must be public
    (409 `channel_settings_conflict`). Turning a channel private keeps its
    members. Unmarking the last default channel while open sign-up is on
    turns sign-up off, and the answer says so (`open_signup_turned_off`).
  - `GET /v1/channels` and the events socket's `conch.channel.v1` carry
    `visibility` and `default`, and a settings change sends the channel
    document. `POST /v0/channels` stays operator-only and makes a private
    channel.

- **Member permissions: a document, `GET`/`PUT /v1/permissions`, and a live
  signal** (#1015, approval-path). What a member or an operator may do is now
  one permissions document, and operator routes ask for the permission they
  need instead of "is an operator".
  - `GET /v1/permissions` returns the document, what the caller may edit,
    warnings, and the credentials issued to others. `PUT /v1/permissions`
    applies patches and the `personal` and `group` presets. It refuses
    operator-column changes from a non-owner, a stale revision, and any cell
    the server doesn't enforce, and it asks for a fresh sign-in.
  - An operator without the needed permission gets `permission_denied`
    naming it, and the refusal is audited. Members and agents get the same
    403 as before. The manager check is now `manage_channels`, and a channel
    the operator isn't in answers 404.
  - `whoami` carries `permissions`, `permissions_revision`, `may_invite` and
    `voice_allowed`. `conch.permissions_changed.v1` tells every signed-in
    human socket when the document changes, and tells one person when their
    role or brake changes.
- **Permissions reach voice, screen share and member links, with live
  effects** (#1016). `use_voice`, `share_screen` and `make_member_links` are
  now enforced, so the `personal` preset applies. This ships with #1015.
  - Withholding `use_voice` closes the voice sockets and removes everyone it
    now withholds, in a room or only watching, before `PUT /v1/permissions`
    answers. It is checked again mid-request (403 `voice_not_allowed`) and on
    every poller pass. No room is rotated.
  - Withholding `share_screen` ends the share at once, and a reclaim after
    losing the right ends the held share.
  - Withholding `make_member_links` refuses new links with
    `invite_not_allowed`, naming the permission. Suspending and resuming a
    link is audited per link.
  - Guests hold no `use_voice` and lose voice. Guests are off in this
    release, so nobody is affected.
- **Set one person's voice permission** (#984).
  `PUT /v1/principals/{id}/voice-permission` (`{voice_allowed}`) is for
  holders of `manage_members`. It removes the person from voice before it
  answers, and a body without `voice_allowed` is refused. Each change is
  audited `voice_permission_changed`, and a repeat is not. The target gets
  `permissions_changed`.
- **A role change that withholds `use_voice` removes the person from voice
  at once** (#1131). `PUT /v1/principals/{id}/role` used to end a withheld
  share but leave the person in the room for up to about 1.5 seconds.
- **The member directory, and managers add any member** (#983).
  `GET /v1/directory/members` lists the community's members and visible
  agents, paged.
  - Everyone sees id, kind, name, role and join time. Holders of
    `manage_members` also see owner, voice and invite flags, and who invited
    them. Guests and agents are refused.
  - With `see_member_directory` a viewer sees everyone. Without it (the
    `personal` preset) a viewer sees themselves and the members of their
    channels.
  - A channel manager can add any member they may know, by id or by name,
    not only people who share a channel. Every other target answers the same
    404 `principal_not_found`. With the directory off, a manager adds only
    channel-mates, so adding can't be used to find out who exists.
- **`conch admin permissions`, and permissions in `whoami`** (#1022).
  `show` prints the matrix, warnings, the preset and which roles you may
  change. `set <permission> --members on|off --operators on|off` checks the
  cell locally before sending anything. `preset personal|group` shows the
  difference and asks first (`--yes` skips the question). A stale revision
  is re-read once and reported, never retried. `conch whoami` prints your
  permissions. A refusal that names a permission now prints it. The TUI part
  is #1148.
- **Desktop app: saved server profiles** (#945). Each server is a profile
  bound to one account on first sign-in. Another account on a bound profile
  is refused, and a second account on the same server is a second profile.
  Switching tears the old profile down (sockets, requests, window and
  partition) and starts the next in a fresh partition, so nothing from
  server A reaches B. Only a member's sign-in is kept. Sign-out and Remove
  forget, delete and revoke it. The profile file and data folder are private
  to you (`0600` and `0700`), and a corrupt file is set aside before
  anything is written. `setServerAddress` is gone, so a page can't re-point a
  profile.
- **Desktop app: sign in only to a listed server release** (#946). Before
  any saved credential is read, the app asks the server's `/healthz` and
  checks the version against `desktop/build/compat.json`, an exact list. An
  unlisted version, or no answer, means no automatic sign-in, and the saved
  credential is left alone for a server the app does support. The screen
  shows both versions with "Check again". A reply that fails validation
  after sign-in is reported as incompatible, not as a network error.
  `--allow-unlisted-server` works only in an unpackaged development build,
  with a visible warning.
- **Desktop app: links, attachments and the clipboard go through the shell**
  (#947). A link opens in your browser only after your own click, tap, Enter
  or Space, and Enter asks first ("Open this link in your browser?", Cancel
  is the default). Links are `http`/`https` only, with no user name, no
  lookalike host and at most 2048 characters, and at most 10 a minute.
  Uploads and downloads use the shell's own client with size limits, and
  Save goes through the native dialog and refuses if the account changes
  meanwhile. Clipboard writes work within 1.5 seconds of your input, and
  reads never do.
- **Web: problem reports for operators** (#1029). Settings has a Reports
  section: the list (newest first), one report with what they did, expected
  and saw, and a closed "Technical details" for diagnostics. Mark filed
  takes an `http(s)` address of 1 to 512 bytes and shows it as a link only
  when the message log would. Only operators see it. There is no wire
  change.
- **Web: a typed `:name:` becomes its emoji** (#1081). Typing the closing
  colon of a known name turns `:tada:` into the emoji. Only typing does it,
  never a paste, a drop, a restored draft or IME composition, and times like
  `12:30:45` and colons inside links are left alone. One Backspace gives the
  text back.
- **Web: a half-typed reply survives a reload** (#1080). It is kept by
  thread root, text only, and forgotten when sent, emptied or closed. It
  always goes to its root's audience, so a kept reply never reaches more
  people.
- **Community wire shapes** (#978, groundwork for the entries above). The
  schema gains channel visibility, the v2 invite family (`member` only), the
  channel and member directories, and the voice permission. The v1 invite
  shapes are byte-identical, and the bump was signed off in ADR-013.

### Changed

- **Web: member actions are in a ⋯ menu on each row** (#1094). People and
  agents get one menu in place of inline buttons: Remove from channel, and
  for an operator on a person, Make manager and Let decide approvals. It
  opens by button, Enter or Space, right-click or long press. A row with
  nothing to offer has no ⋯.
- **Web: channel actions are in a ⋯ menu on each row** (#1135). Invite
  people (for anyone who may invite) opens the invite panel with that
  channel ticked. Rename channel… (for an operator or the channel's manager,
  never a visit) opens the rename form under that row. The rename form that
  sat under the channel list is gone, and a row with nothing to offer has no
  ⋯. It opens the same four ways as the member menu.
- **Web: removing someone from a channel, and pausing invites, ask first**
  (#1083). "Remove from channel" asks "Remove <name> from #<channel>?" with
  focus on Cancel. Ticking "Pause all invites" says no one can make, preview
  or use an invite, links already sent included, until you switch it back.
  Un-pausing doesn't ask.
- **Web: the join form says "name"** (#1082). A refused name on the join,
  invite or guest forms now shows the page's own line for the rule it broke
  and puts the cursor in the name field. "schema: principal name …" no
  longer reaches the person.
- **Web: Edit stops being offered after ten known edits or a final refusal**
  (#1031). A 429 at the limit shows the limit line, not "try again".

### Fixed

- **conch-voice never drops the final state or the closing line** (#1144).
  When the output queue was full, the last managed state and the `Stopped`
  and `Closed` lines could be dropped, so a supervisor or the TUI missed the
  helper's last word. Last lines now have places of their own, and exit is
  still time-bounded.

### Security

- **Voice fails closed after a screen-share grant, and a revocation waits
  only for claims running at the time** (#1089). If the check that the room
  is still live fails after a grant, the share is ended and withdrawn and
  the claim answers 409 `voice_no_session`, where before it answered 200
  with the screen granted. A claim that queues after a revocation starts
  can't lengthen its wait, and is refused.
- **A held screen share is withdrawn when its room is rotated, even if
  LiveKit's DeleteRoom fails** (#1087). Before, a failed DeleteRoom left the
  grant in place until the sweep, up to 30 seconds.

### Docs

- **Mobile design** (#1107, #1106, #1108). A phone interaction spec with an
  accessible flow mockup, a mobile app architecture proposal (ADR-016,
  Proposed, so not a decision yet) with a capability matrix, and a design
  for push delivery and notification privacy. None of it is built.
- **Dependency audit.** RUSTSEC-2026-0429 (zip 0.6.6) is ignored in
  `voice/deny.toml` for the same reason as the three earlier zip advisories:
  the extraction path never runs, because `LK_CUSTOM_WEBRTC` is always set
  (#1167, dropped with #481).
- **Test fixes.** Several flaky tests are fixed, with no change to behaviour
  (#1098, #1104, #958, #1136).

## [0.1.0-alpha.9] - 2026-11-01

These are the core-flow fixes from browser UX audit 3 (first run, the
empty channel, attachments, the phone top bar, a faster first load),
@mentions, reply context and links in messages, and a screen-share
revocation fix. Upgrade with
`conch-server upgrade v0.1.0-alpha.9` from your workstation, or with
`conch-upgrade.sh` on the droplet (docs/deploy.md step 11).

There is no migration and no wire change since `alpha.8`, so rolling back to
`alpha.8` is a plain downgrade.

### Added

- **Attach any file the server accepts** (#1035). The composer's Attach
  button (it was "Attach images") takes any file, by the picker, a paste or
  a drop.
  - A PNG or JPEG still goes as an image, with a preview.
  - Any other file shows in the log as a chip: its name, its size and
    Download.
  - A file that is too large gets one line naming it and the server's limit.
  - Kept files follow the same rule as kept images: a draft that comes back
    is never sent to more people than you chose.
- **A first-run screen for an operator in no channel** (#1032). Instead of
  an empty centre and an endless "Connecting…", it says "You're not in any
  channels yet" and offers three things:
  - **Make a channel**, which opens the form with the cursor in its field;
  - **Invite someone**, which needs a channel first;
  - **Decide how people join**, which opens Settings at Joining.

  On a phone it shows in the Channels view. The members column says "No
  channel open".
- **A loading screen, and a smaller first download** (#1037). conchd gzips
  the web client's own files (HTML, JavaScript, CSS) and nothing else, so
  no API, socket or attachment answer is compressed.
- **@mention completion, and a mark on messages that name you** (#1043).
  Typing `@` and a few letters offers up to 8 of the channel's members
  (never yourself), worked with the arrow keys, Enter, Tab and Escape.
  Enter or Tab inserts `@name `. A message that names you gets a mark at
  its edge, using the same rule that decides a mention notification.
- **A reply shows what it answers** (#1038). Above a reply in the log is
  "Replying to <author>: <the first line of what it answers>", or "Reply
  in a thread" when that message isn't loaded. A message shows "1 reply"
  or "N replies" for the replies loaded in the log, which opens the
  thread. The thread form says "Reply to <author>" and fits a phone
  screen, and Reply and Open thread are at least 44 px square.
- **Web addresses in messages are links** (#1044). Only `http` and
  `https` addresses become links, and they open in a new tab. To make
  lookalike links harder, some addresses stay plain text:
  - an address with a user name or password in it;
  - an address whose site name has letters outside plain ASCII, or is
    written percent-encoded or in its `xn--` form.

  An invisible character never becomes part of a link: inside an address
  it leaves the address as text, and a few end the address where they
  stand.

### Changed

- **An empty conversation no longer claims the channel is empty** (#1034).
  It says "No messages here that you can see yet." and invites a first
  message. Only someone whose history starts when they joined (open
  joining) is also told "Messages sent before you joined aren't shown."

### Fixed

- **On a phone, the connection state stays readable** (#1030).
  "Reconnecting" gets its own row under the top bar's buttons, and nothing
  covers it, down to 320 px wide.
- **Kept images follow their channel across a re-sign-in** (#1067). They
  were kept by channel name, so an image could come back in a different
  channel that had taken the old name while you were signed out.
- **Revoking someone's access waits for a screen share still being
  granted** (#1061). This covers removal from the channel, disabling, and
  revoking a credential or all of them. If one of these lands while that
  person's screen share is being granted, the server answers only after
  the grant has finished and it has asked LiveKit to take it back. Before,
  such a grant could outlive the revocation.
  - If LiveKit fails both to delete the old room and to take the grant back,
    the grant can still remain until the sweep. The follow-ups are #1087 and
    #1089.
  - The same stop path is ready for the permissions page that is coming in
    #1015. This release has no route to change permissions.

### Diagnostics

- **A trace for push-to-talk** (#1041). "Transmitting" lingering after the
  first press couldn't be reproduced: in 60 tries it cleared within 1.7 s.
  To catch it on a live server:
  - in the browser console, run
    `sessionStorage.setItem('conch.web.voice.trace', '1')`;
  - reload the page;
  - after a press that lingers, read `window.conchVoiceTrace`.

  The trace holds no room, token or person. conchd logs the matching steps at
  debug level. #1041 stays open.
- Browser UX audit 4, on `alpha.8`, is in `docs/reviews/browser-ux-audit-4.md`
  (#1078).

## [0.1.0-alpha.8] - 2026-10-31

These are fixes for the biggest problems found by browser UX audit 3
(`docs/reviews/browser-ux-audit-3.md`), drafts that survive a reload, and
the groundwork for admin-configurable permissions. Upgrade with
`conch-server upgrade v0.1.0-alpha.8` from your workstation, or with
`conch-upgrade.sh` on the droplet (docs/deploy.md step 11).

Migration 39 adds the `role_permissions` table (ADR-014). It starts empty,
so every permission reads as its default and nothing anyone can do changes.
A rollback to `alpha.7` restores the pre-upgrade backup: what was written
since the upgrade is lost, and everyone signs in again (docs/deploy.md,
"Rollback with a migration").

### Added

- **Unsent drafts survive a reload** (#1039). What you were typing, who it
  was going to (a whisper's recipients or a net) and a message you were
  editing all come back after a reload or after signing back in.
  - A draft never comes back addressed to more people than you chose. Until
    its recipients are checked it can't be sent, and if they are no longer
    available it stays unsent and says so.
  - Pressing Escape never widens a draft that came back. Only choosing an
    audience yourself does.
  - Drafts are kept for the browser tab only, and signing out clears them
    (except when the network caused it).
- **Emoji shortcodes find common names** (#1036). `:thumbsup:`, `:+1:`,
  `:heart:` and other everyday aliases work, and a search of several words
  ranks the closest match first.

- **Your channel list follows changes live** (#1027). When someone adds you
  to a channel, removes you, or renames a channel you are in, your list
  changes without a reload.
  - This works through a new events-socket document,
    `conch.channels_changed.v1`. It carries no channel names, and only the
    person concerned (or a renamed channel's members) receives it.
  - A page with no channels yet checks again when you come back to it, and
    every 30 seconds.

### Fixed

- **Changing your password no longer signs that page out** (#1000). A
  request still carrying the old sign-in could answer "not signed in" and
  end the session. Now such a request is sent again with the new sign-in,
  for the same person only. A real sign-out still signs you out.
- **On a phone, the voice strip is one row and never covers the message
  box** (#1028). Under Chat and Channels it shows four controls:
  - where you are (tap to open Voice);
  - Hold to talk;
  - Mute;
  - Leave.

  Everything else is on the Voice tab. At 320 px wide, the message list
  grows from 96 px to 272 px.
- **Signing in with a password and code counts as recent proof** (#1033).
  For ten minutes after such a sign-in, an operator is not asked to prove
  it again before a sensitive change.
- **A second whisper to the same people stays a whisper** (#1066). If you
  started a new whisper, or added an image to one, while your previous
  whisper to the same people was still being sent, the composer could fall
  back to the whole channel when the first was accepted, and the next Send
  went to everyone. A finished send now never changes the audience of a
  newer draft.

### Changed

- **Operator powers now come from a permissions table, not the role**
  (#1013, #1014; ADR-014). Today every operator still holds every operator
  permission, so nothing anyone can do changes. Once the admin console
  lands (#1015), an owner can turn individual permissions on or off for
  operators and members. Refusals by a store check now also guard renaming
  a person and revoking their sign-ins.

## [0.1.0-alpha.7] - 2026-10-30

Upgrade with `conch-server upgrade v0.1.0-alpha.7` from your workstation, or
with `conch-upgrade.sh` on the droplet (docs/deploy.md step 11). Migration 38
adds message editing (the `edited_at` column and the revisions table), so a
rollback to `alpha.6` restores the pre-upgrade backup: what was written since
the upgrade is lost, and everyone signs in again (docs/deploy.md, "Rollback
with a migration").

### Added

- **Edit your own message** (#845). Each of your own text messages has a ⋯
  menu (also reached by right-click, a long press, or the keyboard) with
  **Edit**.
  - **Limits:** an edit is allowed for an hour after you send it, up to ten
    times.
  - **Keys:** Enter saves, Shift+Enter adds a line, and Esc cancels.
  - **What others see:** the new text arrives live with an **(edited)**
    marker. Only you can open **Earlier versions**.
  - **Search** finds the new text only.
  - **Nothing else changes:** an edit sends no notification, and the
    message's attachments, audience, reactions and replies stay as they
    were. Approval requests can't be edited.
  - **API:** `PUT /v2/channels/{channel}/messages/{message_id}/body` and
    `GET …/revisions`. Agents can't edit. Owners see a `message_edited` row
    in the audit log, with no text.

### Changed

- **No minimum password length** (#975, #977). A password can be as short
  as you like, but not empty, and at most 128 characters. Every way of
  setting one accepts this: sign-up, invite, change, reset and operator
  setup. The browser and the CLI no longer ask for 15 characters.
  - **Still refused:** passwords that are only spaces, that repeat a short
    pattern (`aaaa`, `abab`), or that contain your name.
  - **Note:** common short passwords such as `password` are accepted.
    Sign-in rate limits (five failures per name per ten minutes) are the
    protection.
- **Guests are turned off for now** (#1005). No route starts a guest visit
  (`403 guests_disabled`). The settings and invites can no longer admit
  guests (`409 join_policy_conflict`). The web client no longer offers guest
  entry. A server upgraded with guests on turns them off at start, audited as
  `system`; a bare address open to both is then open to accounts only. Visits
  already live can still end or become accounts. No guest data is deleted.

## [0.1.0-alpha.6] - 2026-10-30

Upgrade with `conch-server upgrade v0.1.0-alpha.6` from your workstation, or
with `conch-upgrade.sh` on the droplet (docs/deploy.md step 11). Migration 37
adds the reactions table, so a rollback to `alpha.5` restores the
pre-upgrade backup: what was written since the upgrade is lost, and everyone
signs in again (docs/deploy.md, "Rollback with a migration").

### Added

- **The phone layout: Chat, Channels and Voice** (#929). On a phone the web
  client has three tabs along the bottom. **Voice** is where you join and leave
  voice, talk, mute and see who is in the room. A thin bar on the other tabs
  shows you are still connected. Before this release a phone had no way to
  join voice.
- **An emoji picker, and `:shortcode:` completion in the message box** (#763).
  - The picker searches by name.
  - Typing `:fire` offers matches, and Enter or Tab inserts the chosen one.
  - The catalog is Unicode 18.0, vendored and generated (#953).
- **Message reactions on the server** (#765, `docs/design/message-reactions.md`):
  a durable record of (message, person, emoji) with derived counts. REST:
  `PUT` and `DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}`
  (idempotent; answer `conch.reaction_summary.v1`), `GET .../reactions`,
  `GET .../reactions/{emoji}?after=&limit=` (who reacted), the batch
  `GET /v2/channels/{channel}/reactions?messages=1,2,3` (at most 100), and two
  moderation removals for a channel's managers and operators. Four MCP tools
  (`set_reaction`, `remove_reaction`, `read_reactions`, `list_reactors`) over the
  same code; live updates as `conch.reaction_summary.v1` frames on
  `/v1/events/ws`. Reactions follow the message's visibility (a hidden message,
  whisper, net or the part of history before a guest's bound has none to read),
  keep their rows when the reactor loses access, and are audited when they
  change. **Migration 37** adds the `message_reactions` table; as for every
  migration, going back to an earlier binary means restoring the pre-upgrade
  backup. See README.md, "Reactions".
  The browser doesn't show reactions yet (#766).
- **A release delay for push-to-talk** (#965). It's a slider under Voice
  options, from 0 to 2 seconds, kept per tab.
- **Screen-share companions on the server** (#933, #932). A person in a
  voice room can get a second token that publishes only their screen, or
  only watches. The server counts it as the same person in presence and
  occupancy. This is for the desktop app, which is not released yet.
- **Desktop app groundwork** (#940, #941, #942, #944). This is the packaged
  Electron shell, its credential vault and its REST client. It is built and
  tested in CI but not yet shipped.
- **The voice helper's Linux events socket** (`--events-pipe`, #937) and its
  attach line (#893).

### Changed

- **The end of a push-to-talk phrase is no longer cut off** (#965). The browser
  dropped audio it had captured but not yet sent, so the 100 ms release tail
  was heard as about half of that. The default is now 200 ms, which is heard
  as about 150 ms.
- **"Transmitting" now means audio is actually going out** (#965). While a
  press waits for the server's answer, the voice strip says "Waiting for the
  server".
- **Losing focus shuts the push-to-talk microphone at once** (#965), without
  the release delay. A press still waiting for the server's answer never
  opens after focus is lost.
- **Open-mic detection is faster** (#965). It reads the level every 10 ms
  instead of every 50 ms.

## [0.1.0-alpha.5] - 2026-10-29

Upgrade with `conch-upgrade.sh` (docs/deploy.md step 11). Once the droplet
has the `conch-server` scripts, `conch-server upgrade v0.1.0-alpha.5` does it
from your workstation; on a droplet installed from an earlier release, run
`conch-server sync --scripts-ref v0.1.0-alpha.5` first. There is no
migration, so a rollback to `alpha.4` keeps the data as it is.

### Added

- **`conch-server`, to run more than one Conch server on the droplet from
  your workstation** (#861): `new`, `list`, `upgrade`, `rm` and `sync`, in
  `ops/conch-server` (docs/deploy.md, "A second instance").
  - `new <name> [--temporary]` makes the server's DNS records, its own user,
    data directory, LiveKit key, env file and Caddy block on the droplet,
    starts it, and shows the first operator's setup link on your terminal
    only.
  - `rm <name>` takes a final backup, then removes the server and its DNS
    records. It asks you to type the name, and refuses a normal (not
    temporary) server without `--force-normal`.
  - `list` shows every server with its port, mode and health. `upgrade <tag>`
    upgrades them all.
- **Paused invites point an operator at the switch** (#909). When an
  operator's invite is refused because invites are paused, the invite panel
  says the switch is in Settings → Joining and guests, with a button that
  opens that section. A member still sees only "Invites are paused on this
  server for now."

### Changed

- **The managed voice helper treats a failed write to its events channel as
  the owner having gone** (#894), as it already treats the end of its input.
  It stops within the owner-loss bound instead of running on unheard. A
  write that is merely interrupted or would block doesn't count.
- **The voice helper subscribes to the tracks it plays by rule** (#906),
  ready for the desktop app's screen-share participant: never the person's
  own companion, and only microphones when the companion plays shared
  sound. With no companion, which is every session today, it plays every
  remote audio track as before, and it subscribes again after a full
  reconnect.

### Fixed

- **`conch-backup.sh` no longer treats a normal server as temporary** when
  its env file has `CONCHD_MODE=temporary` followed by another `CONCHD_MODE`
  line (#885). systemd uses the last one, so such a server was running as
  normal while its backups stayed local-only. Anything ambiguous now backs
  up as normal, and asks for an off-site destination.
- **`conch-server` reuses one SSH connection across its steps** (#927).
  The droplet's firewall refuses a sixth SSH connection within 30 seconds,
  and `new` opened one per step, so it failed partway through installing the
  scripts. The shared connection closes after 15 idle seconds, so a long
  wait for DNS can mean one more.

### Internal

- The voice helper's audio backend is chosen per platform (#892), ready for
  a Windows backend. There is no change on Linux.
- Three flaky tests were fixed (#632, #689, #920), and the CLI test build
  now explains a failure to read its version-control status (#886). The Linux
  desktop design is recorded (docs/design/linux-desktop.md, #769).

## [0.1.0-alpha.4] - 2026-10-28

Upgrade with `conch-upgrade.sh` (docs/deploy.md step 11). There is no
migration, so a rollback to `alpha.3` keeps the data as it is.

### Added

- **The Conch icon in the browser tab** (#917): the app icon's dark tile, in
  place of a blank tab.

### Changed

- **A first password set without its enrolment code** now answers 403
  `enrollment_proof_required` instead of `reauth_required` (#815). The
  browser points at the enrolment-code field, and `conch password set` asks
  for `--proof`, instead of asking a member with no password to confirm
  their password.
- **`conch-voice` refuses an empty or space-padded `audio.input` or
  `audio.output`** in `voice.toml` as a bad configuration naming the key
  (#691). The device layer trimmed such a name, so a blank one silently
  meant the default device and a padded one (`" mic "`) meant `mic`. Remove
  the padding to keep the same device; for the default, write `default` or
  remove the key.

### Fixed

- **Push-to-talk always ends when the microphone stalls** (#686). If the
  microphone stopped delivering during the release tail, the transmission
  never ended and the status kept saying "transmitting". It is now cut once
  the tail and a further 50 ms have passed with no frame.
- **The voice helper's and the TUI's control-line readers agree on two more
  cases** (#690): both refuse a `\u` escape of an unpaired surrogate as
  malformed, and both refuse an empty `error`, `reason` or `ptt_problem`.

## [0.1.0-alpha.3] - 2026-10-28

A small build so an operator can resume invites from the browser. Upgrade
with `conch-upgrade.sh` (docs/deploy.md step 11). There is no migration, so a
rollback to `alpha.2` keeps the data as it is.

### Added

- **Pause and resume invites in the browser** (#882): a "Pause all invites" switch
  in Settings → Joining, beside the guest-joining pause. It does what
  `conch admin invite pause|resume` does. Restoring a backup pauses both, on
  purpose, and until now invites could only be resumed with the CLI.

### Fixed

- After a cancelled re-authentication, Settings → Joining no longer says it
  needs "a code" from an operator who has no authenticator.

## [0.1.0-alpha.2] - 2026-10-28

The second alpha build. Operators can sign in with a password alone, and
short-lived test servers have their own mode. Upgrade with
`conch-upgrade.sh` (docs/deploy.md step 11). Migration 36 adds the server's
mode record; a rollback to `alpha.1` restores the pre-upgrade backup.

### Added

- **Password-only operator sign-in** (ADR-012). With
  `CONCHD_OPERATOR_TOTP=optional` in the instance's env file, an operator who
  has not enrolled an authenticator signs in, re-authenticates and changes
  their password with the password alone. An operator who enrolled one is
  always asked for its code. The default stays `required`. Switching back to
  `required` signs operators' browser sessions out and logs how many
  operators still have no authenticator.
- **Temporary servers** (ADR-011). `CONCHD_MODE=temporary` makes a
  short-lived server:
  - password-only operators, as above;
  - every user sees "Temporary server: no backups, and it may be removed";
  - backups are local only, with no off-site copy.
- **Setup without an authenticator.** Where the server allows it, the
  browser's setup page offers **Skip** after the password, and `conch setup`
  asks "Set up an authenticator now? [y/N]".
- **Setup links.** `conchd operator setup --link --origin https://<host>`
  prints a link that opens the setup page with the token filled in; nothing
  is spent until you press Continue.
- **Replies in the browser**: one-level threads, with the audience inherited
  from the message replied to.
- **A private microphone test** in the voice panel: a level meter, and your
  own voice played back only if you ask, with nothing sent anywhere.

### Changed

- The browser and `conch` ask an operator for an authenticator code at
  re-authentication and password change only when one is enrolled.

### Fixed

- **Security:** rotating a browser session
  (`POST /v1/credentials/{id}/rotate`) produced a credential that was no
  longer treated as a session, so it skipped recent re-authentication for up
  to its 12-hour expiry. A rotated session now stays a session.
- A password-only operator's browser sign-in is kept for that tab instead of
  being revoked straight after.
- The deployment runbook now matches the first real droplet run.

## [0.1.0-alpha.1] - 2026-10-27

The first tagged build: the private communications alpha (ADR-008), deployed
on one droplet for invited testers. Pre-1.0: wire and storage formats may
change between alpha builds. What testers can expect, and what does not work
yet, is in [docs/alpha-tester-guide.md](docs/alpha-tester-guide.md).

### Added

- **Browser client** at `/app/`, served by `conchd`: channels, one-level
  threads, unread badges kept live, mentions, notifications and per-channel
  mute, search in the current channel, and pasted or attached images with
  private inline previews.
- **Voice and screen share** through an optional LiveKit server: voice
  channels with mute, deafen and push-to-talk, and screen share with sound.
- **Invites and onboarding** (ADR-009): personal invites and time-limited open
  links; temporary guests; password accounts made directly or by converting
  a guest; return sign-in from a new browser; sign out everywhere.
- **Operators** sign in in the browser with a password and an authenticator
  code, re-authenticate for sensitive actions, and recover a lost account
  from the host (`conchd operator recover`).
- **Delegated administration** (ADR-010): a server owner, delegated
  operators, and channel managers who manage their own channel's members and
  name, in the browser and through `conch admin`.
- **Isolation**: each person sees only the channels they belong to; guests
  never see history from before they were admitted, and cannot decide
  approvals.
- **Agents** connect over MCP, as before, beside people in the same channels.
- **Deployment** on one droplet (`docs/deploy.md`): systemd units, Caddy,
  LiveKit with TURN/TLS, nightly encrypted off-site backups, upgrade, rollback
  and a restore drill.
- Every build says which it is. Release builds report their tag, `make build`
  reports `git describe`, and a plain `go build` reports its commit. `conchd
  version`, `conch version`, `GET /healthz`, `GET /v1/whoami` (a new optional
  `server_version` field), `conch whoami` and the web client (sign-in page and
  the lobby footer) show it.
- Tags with a pre-release suffix produce a GitHub pre-release.
