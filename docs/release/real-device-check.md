# Real-device release check

Run this check before tagging each release candidate starting with
`v0.1.0-alpha.29`. Allow about 10 minutes with staging ready. Nick runs it, or
the principal runs it with Nick at the machine.

At the release PR’s head, run `make rust-build` to build the helper,
then run `CONCH_RELEASE_VERSION="$candidate_tag" make desktop-deb` with the
intended release tag in `candidate_tag`. Install the resulting `.deb` from
`desktop/dist/` on Nick’s Pop!_OS COSMIC machine. Have an Android or browser
client signed in as a second user. Join the same staging voice room on both
clients and have a second staging server with voice available for the
server-switch check.

Copy the record below to the release issue. Mark each item **Pass** or
**Fail** and add a short note about what you observed. A missing record
blocks the tag. A failed item blocks the tag unless Nick waives that item in
writing on the release issue.

## Release issue record

- **Candidate version and commit**
- **Release PR, CI run, and the commit the `.deb` was built from**
- **Tester and date**
- **Staging servers and second client**

1. **Keyboard and Mouse 4 push-to-talk.** Bind the keyboard talk key on the
   desktop. Speak while holding it and again after releasing it. The second
   client hears you while you hold it and stops hearing you when you release
   it. Repeat with Mouse 4 bound as the talk key.

   **Result** ___ · **Note** ___

2. **Push-to-talk on a second server.** Add and switch to the second staging
   server. Join a voice room there on both clients and repeat the push-to-talk
   check.

   **Result** ___ · **Note** ___

3. **Window share with sound.** Share a window with moving content and app
   audio for two minutes. Speak in the call during the share. The watcher
   sees no freeze and hears the app audio. The shared stream carries no call
   audio.

   **Result** ___ · **Note** ___

4. **No echo.** With both clients in one voice room and both microphones
   open, speak from each in turn and listen for your own voice coming back.
   Neither client hears an echo.

   **Result** ___ · **Note** ___

5. **Mute and deafen.** Toggle mute and deafen in turn on the desktop and
   try to talk in each state. The other client sees each state and hears no
   mic audio in either. While deafened, the desktop hears no room audio when
   the other client speaks. See [#2614](https://github.com/njdaniel/conch/issues/2614).

   **Result** ___ · **Note** ___

6. **New voice or sharing behavior.** Try each new voice or sharing change
   called out in the release notes once. Record the result and a note for
   each change. If the notes list none, record **Pass** and say so.

   **Result** ___ · **Note** ___
