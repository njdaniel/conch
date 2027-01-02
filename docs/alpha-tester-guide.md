# Conch alpha: a guide for testers

This guide covers chatting, talking and sharing your screen with your group
in the browser. You can also test a matching [Linux](desktop/linux.md) or
[Windows](desktop/windows.md) desktop preview, or the signed
[Android voice preview](mobile/android-install.md).

This guide is for the alpha's pre-release builds. Find the build version under
**Settings**. The gear is at the bottom of the left sidebar on a computer and
at the top right on a phone. Include the version when you report a problem.

## What you need

- A computer with Chrome, Edge, Firefox or Safari, or a phone or tablet with its usual
  browser, kept up to date. All of them should work: finding out whether they do is
  part of the test.
- Headphones, if you will use voice. They stop the others hearing themselves back.
- The invite link you were sent.

Please keep invite links to yourself. Anyone who has a member link can use it
to join.

## 1. Open your invite

1. Open the member link you were sent, in the browser you want to use Conch in.
   Use that link, not the bare server address. The address is a sign-in page;
   it offers account creation only if the owner has turned on open sign-up.
2. The page says **You are invited to Conch**, and shows:
   - who invited you;
   - which channels you will be in;
   - when the invite expires.
3. The long code at the end of the link disappears from the address bar as soon as
   the page opens. Keep the original link somewhere private if you need it again.

If the page says **This link can't be used**, the link may have expired, reached
its use limit or been closed. Ask the person who sent it for a new one. Member
links can be reused unless a use limit was set. Keep yours private.

If the page says you are already signed in as someone else, choose **Continue as a
new person** only if you mean to make a second account. Otherwise choose **Go back**.

## 2. Choose a name

1. Type the name you want the others to see, under **Your name**.
2. Under **Choose a password**, choose a password, then **Type the password again**.
3. Choose **Create account**. You start in the default channels, with their full
   history. If the link names other landing channels, you start there instead.
   If there are none, your channel list is empty. Ask the person who invited you
   to add you, or use **Browse channels**.

Voice is on for new members, unless the server's permissions withhold it. There
are **no guests for now**. Every newcomer makes an account.

Names are unique on the server. If the page says **That name is taken. Choose
another.**, someone already has it, or a name that looks too much like it (for
example the same name in capitals, or with a zero for an "o"). What you typed stays
in the box, so you can change it and try again. Names that begin with `hidden-` are
reserved.

Use **Settings → Change your name** to update your name up to five times a
day. Your old messages show your new name. Use **Settings → Profile picture**
to add, change or remove your picture.

## 3. Stay signed in

- You stay signed in on this browser, even after closing the tab or the whole
  browser. Every tab of Conch in this browser is signed in as you.
- Your sign-in lasts as long as you keep using it. If you do not use Conch for a long
  time (90 days, unless you were told otherwise), it ends.
- A private or incognito window forgets you when it closes. So does a browser set to
  clear site data on exit. Use a normal window.

Under **Settings** there are two buttons:

- **Sign out** ends your sign-in on this browser, in every tab.
- **Sign out everywhere** ends every sign-in you have, on every device.

To return after signing out, use your name and password on the sign-in page.
If you forget your password, choose **Forgot password?** on the sign-in page.
Use a saved recovery code or request an operator-assisted reset. Older accounts
without a password need a sign-in link. [Account recovery](manual.md#recovering-an-account)

To use Conch on a second device or another browser, sign in with your name and
password. A new member link would make a second, separate account instead.

If the page says **Signed out: the credential is no longer valid**, your sign-in has
ended: it expired, or your access was removed. Tell the person running the test.

## 4. Chat

Choose **Browse channels** beside your channel list to find other public channels.
Choose **Join** beside one to enter it and read its full history. The directory
also lists private channels you are already in. Other private channels are not
listed; ask a channel manager or operator to add you.

- Your channels are listed on the left (in a row at the top on a phone). A number after a
  channel's name is how many messages you have not read yet.
- Type in the box at the bottom of the conversation and press Enter to send.
- Your name, the server address and the connection are at the bottom of the left
  sidebar on a computer and in the top bar on a phone. When all is well a phone
  says **Connected**, and a computer shows only a coloured dot on your picture.
  **Members** in the top bar shows who is in the channel.
- If your connection drops, it says **Reconnecting**, and the conversation says **This
  conversation may be out of date**. You do not need to do anything: when the
  connection comes back, Conch catches up on the messages you missed, each one once.
- If a message of yours says **Not confirmed: check the conversation before
  retrying**, look whether it arrived before sending it again.
- If a message with a file waited for more than a day, the server may have deleted
  the file. The message then says **Not sent** and that the file is **no longer on
  the server**. **Retry** uploads it again. After a reload the tab no longer has the
  file. If the message did not arrive, choose the file again in a new message; your
  text is still there to copy.

For a private conversation, choose **Message** on someone’s member row or
profile. Open **Direct messages** to return to it. Choose **Call** in the
conversation for a private voice call if the server has LiveKit.
[Direct messages](manual.md#local-direct-messages)

## 5. Voice and the microphone

The voice bar shows whether you are in voice and whether your microphone is in use.
On a computer it is along the bottom, and names are listed under the channel.
On a phone, open the **Voice** view for the list and the full controls.

1. Open the channel you want to talk in, and choose **Join voice**.
2. Your browser asks whether Conch may use your microphone. Choose **Allow**. If you
   blocked it by mistake, allow the microphone in the browser's settings for this
   site, then join again.
3. You are in. Everyone in the channel's voice is listed. Whoever is talking is marked
   **(speaking)**.

There are two ways to talk. The browser starts in **Open microphone**. **Open mic**,
beside the talk control, switches between the two in one tap. On a phone it is on
the voice strip. The same choice is under **Voice options**, **Microphone**. The
choice is remembered per browser.

- **Open microphone.** Your voice is sent when you speak. The level
  meter in the strip shows it. Use the slider under **Voice options** with the
  meter: move it until the meter opens the microphone for your voice but not for
  the noise around you.
- **Push to talk.** Hold the talk key while you speak, and let go
  when you have finished. The talk key is the backtick key, `` ` ``, which on most
  keyboards is just below Esc. **Change talk key**, under **Voice options**, sets another. On a phone or a touch
  screen, press and hold **Hold to talk** instead.
  - The talk key works only while the Conch tab is the one in front, and not while you
    are typing in a box. Switching to another tab or app shuts the microphone at once, without the
    release delay below; press the key again to talk.
  - The microphone stays open a moment after you let go, so your last word is not cut:
    **Release delay**, under **Voice options**, sets how long (200 ms at first).
  - The strip says **Transmitting** while you are heard. Just after you press it may
    say **Waiting for the server** for a moment: you are not heard yet.

In a noisy room, or if others hear an echo, switch to **Push to talk**.

The other buttons:

- **Mute** stops you being heard. **Unmute** undoes it.
- **Deafen** stops you hearing anyone, and mutes you too. **Undeafen** undoes it.
- **Leave voice** leaves.

Good to know:

- On a phone, voice keeps working only while the Conch page is open on the screen.
  Locking the phone or switching apps cuts it.
- You can be in voice on one device at a time. Joining from a second device takes
  over, and the first one says "You joined voice on another device." It stays out
  until you press **Join voice** there again.
- **Voice is unavailable right now; chat still works** means the voice service is
  down for a moment. Conch keeps trying by itself.

## 6. Share your screen

You can share your screen with others in a channel’s voice room. Up to six
people in the room can share at once.

1. Join voice (section 5).
2. If your browser can share, open **Voice options → About talking** to see what
   sound it can share (see the table below).
3. Choose **Share screen**. Your browser asks what to share: a browser tab, a window or
   the whole screen.
4. To share sound, tick the browser's box for sharing audio (it may say "Share tab
   audio" or "Share system audio").
5. Afterwards, the page says whether sound is being shared.

To stop, choose **Stop sharing**, or use the browser's own stop button. Leaving voice
stops it too.

**Careful:** if you share the whole screen, or the browser window Conch is in, the
others see the Conch page too, chat included. Sharing one tab, or another app's
window, avoids that.

**What sound your browser shares:**

| Your browser | Share a screen | Sound it shares |
| --- | --- | --- |
| Chrome or Edge on Windows | yes | a tab's sound, or the whole computer's sound when you share the whole screen |
| Chrome or Edge on a Mac or Linux | yes | a tab's sound only |
| Firefox or Safari | yes | no sound |
| iPhone or iPad | iOS 27 Safari needs a Conch device test | no |
| Chrome on Android | not known yet: please try it | no |

This is what the browsers say they do. Part of the test is finding out whether it is
true, so please tell us when it is not.

## 7. Watch a share, also on a phone

- Look for **LIVE** beside the sharer’s name. Voice can preview up to four
  streams that provide a preview layer. Previews are silent, appear as stills
  on phones and are disabled with data saver. Choose **Watch stream** to view
  the selected share.
- **Full screen** fills your screen. On a phone, the picture fits the screen.
  Escape or **Leave full screen** brings the window back.
- The share's sound has its own volume and **Mute share**, apart from the voices.
  Deafen silences the share too.
- On a phone, the browser may not play sound by itself. Choose **Tap to play sound**.
- **Stop watching** closes the share.

You can watch without using a microphone: choose **Watch only** instead of **Join
voice**. Your browser does not ask for the microphone. If you want to talk later,
choose **Use microphone**.

On a phone, keep the Conch page open on the screen while you watch.

## 8. Your camera

You can turn on a camera in a channel's voice, and the others in the voice can see it.

**Some servers have the camera turned off for members.** If you are in voice and see no
**Camera** button, your server has not turned it on for you.
**Voice options** then says **Camera is off for you on this server.** Ask the person
running the server. It is meant for one-to-one calls and small groups: up to 9 cameras at
once.

**Turn it on**

1. Join voice (section 5).
2. Choose **Camera**. Your browser asks whether Conch may use your camera. Choose
   **Allow**. If you blocked it by mistake, allow the camera in the browser's settings
   for this site, then choose **Camera** again.
3. The page says **Starting your camera…**. Then you see two things, one after the other:
   - **Camera in use**: the browser has your camera, and nothing is sent yet.
   - **Sending video**: your picture is going to the others.
4. A video view opens above the conversation with your own picture in it, labelled
   **You** and mirrored like a mirror. **Hide self-view** hides only that tile; you are
   still sending.

Joining voice, unmuting and sharing your screen never turn the camera on. Only the
**Camera** button does, and there is no key for it. Muting or deafening does not touch it
either.

**Choose or test a camera.** Under **Voice options**, **Camera** lists your cameras once
you have turned the camera on or tested it. **Test camera** shows your picture with the
words **Preview: not sent**: nobody sees it, and it stops when you close **Voice
options**. If the camera you chose is not plugged in, the page says **Your chosen camera
is not connected.** It does not use another one for you.

**Turn it off.** Choose **Camera** again. Leaving voice and signing out turn it off too,
and so does changing channel. Conch lets go of the camera, so its light goes off. If you
want to check, look at the light.

**It never turns itself back on.** If your connection drops, someone turns your camera
off, you join from another device, or you unplug the camera, it stays off, and the page
says why: for example **An operator turned off your camera.**, **Your camera was turned
off.** or **Camera disconnected. Choose a camera in Voice options.** Choose **Camera**
when you want it again.

**Watching others**

- When someone has a camera on, the voice buttons show **Show video (2)**, with the
  number of cameras. Choose it to open the video view. **Hide video** closes it. Another
  person turning on a camera never opens it for you.
- Up to 9 people each get a tile. Someone without a camera shows their initial and
  **Camera off**. Whoever is talking has a ring and the word **speaking**; the view does
  not jump to them.
- Choose a tile (**Enlarge** and the person's name) to make it big. **Back to grid**, or
  Escape, brings the others back. **Full screen** works as for a share.
- If someone shares a screen and you are watching it, the share is the big picture and the
  cameras sit beside or below it.

**Who sees you, and what happens to it**

- Everyone in the channel's voice can see your camera, as they can hear you.
- The picture is encrypted on its way to the server and on its way from the server to each
  person. It is **not end-to-end encrypted**: the voice service, and the person who runs
  the server, can see it.
- **Conch does not record anything.** But anyone watching can record their own screen,
  and nothing can stop that. Only turn the camera on where you are comfortable with that.

**On a phone**

- Video appears only in the **Voice** view. In **Chat** or **Channels** you receive no
  video, so it spends no data. Your own camera keeps sending, and the voice strip says
  **Camera on**; choose it to go to Voice.
- **The camera stops when the page leaves the screen**: the phone locks, or you switch
  apps. It does not come back by itself when you return; choose **Camera**.
- The camera that faces you is used first, at a smaller picture than a computer sends.
  Pick the other one under **Voice options** if you want it; Conch remembers.

How many cameras a server can carry has not been measured yet. If a call with several
cameras stutters, tell us how many there were and what you used (section 10).

## 9. Which browser for what

| | Chat | Voice | Talk key | Share a screen | Share its sound | Watch a share | Send a camera | See cameras |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Windows, Chrome or Edge | yes | yes | while the tab is in front | yes | a tab, or the whole computer | yes | not known yet | not known yet |
| Mac, Chrome or Edge | yes | yes | while the tab is in front | yes | a tab | yes | not known yet | not known yet |
| Linux, Chrome or Edge | yes | yes | while the tab is in front | yes | a tab | yes | not known yet | not known yet |
| Firefox or Safari, any computer | yes | yes | while the tab is in front | yes | none | yes | not known yet | not known yet |
| iPhone or iPad | yes | yes | while the page is on screen | iOS 27 Safari unverified | no | yes | not known yet | not known yet |
| Android, Chrome | yes | yes | while the page is on screen | not known yet | no | yes | not known yet | not known yet |

The three share columns are about screen sharing. Like the table
in section 6, this one says what the browsers say they do. Tell us what really
happens on yours.

The two camera columns are about section 8. **Nobody has tried a real camera in any of
these yet.** The project's own tests have tried only Chrome's built-in fake camera, on
Linux, so every camera cell says "not known yet" and part of the test is filling them
in. Please try, and tell us what worked and what did not.

## 10. Report a problem

When something goes wrong, report it from inside Conch. It takes a minute, and it
sends us what we need to find the cause.

1. Choose **Report a problem** under **Settings**. It is also offered when the
   page cannot reach the server.
2. Answer the questions:
   - **What you did**;
   - **What you expected**;
   - **What happened instead**;
   - **How often does it happen?** (every time, sometimes, or once so far).
3. Choose **Review report**. The page shows **exactly what will be sent**. Besides your
   answers, that is: the version, your browser and system, your screen size, whether
   you were in voice or sharing, and a list of recent connection events (when the
   connection dropped and came back, and which requests failed). It never includes
   your messages, the channel names or your sign-in.
4. Choose **Send report**, or **Edit** to change something first.
5. The page says **Thank you. Your report was sent as number** and a number. Keep the
   number, in case we ask you about it.

Please do not put passwords, invite links or anyone's private details in your answers.
Every report is read by the person running the test before anything from it is made
public, and names are taken out.

If you cannot reach Conch at all, tell the person running the test instead. Say what
you did, what happened, the version from **Settings** if you saw it, and
your device and browser.

## 11. What is known not to work yet

If you see "Temporary server: no backups, and it may be removed. Don't keep
anything here you need.", this server is for short-lived tests. Its messages and
uploads may disappear when it is removed, and there is no off-site backup to
recover them from. Keep anything you need somewhere else.

- **No guest visits.** You cannot look in as a guest, without an account; that is
  turned off for now. Every invite makes an account.
- **The talk key works only while the Conch tab is in front.** A key that works while
  a game or another app is in front is available to test in the
  [desktop previews](../README.md#platforms).
- **On a phone, voice and watching stop when the page leaves the screen** (the phone
  locks, or you switch app). The camera stops then too, and stays off until you choose
  **Camera** again.
- **On a phone, video shows only in the Voice view.** In Chat and Channels you receive no
  camera video.
- **No camera from the desktop app or the terminal app.** The terminal app
  (`conch`) can say who has a camera on, and an operator can turn one off with it, but
  it cannot send or show one. Use the browser or test channel cameras in
  the [Android preview](mobile/android-install.md).
- **The camera can be off on your server** until the owner turns it on, and how many
  cameras a server can carry has not been measured. A call with many cameras may stutter.
- **Not every browser can share, or share sound.** See the tables in sections 6 and 9.
- **A private window forgets your sign-in.** Use your name and password to return. See
  section 3.
- **On a slow connection, a message you send may show twice for a moment** while it is
  being sent. It settles to one.
- **A share stops if the sharer's connection drops** for more than a few seconds. The
  page says so; share again.

## 12. Switching servers

You may be invited to more than one Conch server. Each server has its own address,
such as `https://chat.example` and `https://other.example`, and the address is what
your browser goes by:

- Your browser keeps a separate sign-in for each server's address. Signing in, or out,
  on one never changes another.
- Keep one tab, or one bookmark, per server. To switch, go to that server's tab.
- An invite to another server opens that server, and makes your account there.
- One browser holds one sign-in per server. To be signed in to the same server as two
  different people, use a second browser.

**In the desktop app**, add each server to the app’s server list and select it
when you want to switch. Check the [matching release](../README.md#platforms)
for each server.

**If you also use the terminal app** (`conch`): it keeps its sign-in in a settings
folder. For a second server, or a second person, give each its own folder, by setting
`CONCH_CONFIG_DIR` to that folder before you sign in and whenever you run `conch`.
The [manual](manual.md#4-human-side-conch) explains it, under "Human side".
