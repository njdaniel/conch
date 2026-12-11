# Conch for Windows

**Status: technical preview.** The Conch desktop installer for Windows x64
is unsigned. Use a Conch server that matches the desktop app's release.

## Install

1. Open **Get the app** on your server’s sign-in page and download the Windows
   installer. If the link is absent, find the server’s version on the
   [releases page](https://github.com/njdaniel/conch/releases).
2. [Verify the installer](#verify-the-download), then open it. If Windows
   SmartScreen shows **Windows protected your PC**, select **More info**, then
   **Run anyway**. Windows may show an unknown publisher warning for the unsigned preview.
3. Follow the installer prompts. Conch installs for your Windows account.
4. Open **Conch** from the Start menu and sign in to your server.

## Verify the download

Download `checksums.txt` from the same release into the folder holding
`Conch-<version>-unsigned-preview-setup.exe`. The version in the filename is
the release tag without the leading `v`.

In PowerShell, open that folder and enter the exact published tag when
prompted. Compare the SHA-256 printed for the installer with its entry in `checksums.txt`.

```powershell
$tag = Read-Host 'Published release tag (including v)'
$installer = "Conch-$($tag.Substring(1))-unsigned-preview-setup.exe"
Get-FileHash -Algorithm SHA256 -LiteralPath $installer
Select-String -LiteralPath .\checksums.txt -SimpleMatch $installer
```

With the GitHub CLI signed in, verify the installer's build provenance in
the same PowerShell session. Continue only if the hashes match and this
check succeeds.

```powershell
gh attestation verify $installer --repo njdaniel/conch --signer-workflow njdaniel/conch/.github/workflows/release.yml --source-ref "refs/tags/$tag"
```

## First voice call and watching a share

The preview can watch screen shares. Sending a share from the Windows
desktop app is unavailable.

Windows Defender Firewall may ask whether to allow network access the first
time you use voice or watch a screen share.

- **conch-voice** is the native voice helper. Windows may show **Publisher:
  Unknown** for the unsigned preview.
- **Conch.exe** is the desktop app, which also handles watching screen shares.

On the test VM, choosing **Cancel** on both prompts still allowed voice and
screen-share watching to work. The preview installer leaves firewall settings
alone. Installer-managed rules are deferred until the Windows signing
decision ([#780](https://github.com/njdaniel/conch/issues/780)).
