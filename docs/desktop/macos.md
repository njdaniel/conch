# Conch unsigned macOS preview

**Status: validation.** The unsigned desktop build targets Apple silicon
with macOS 15 or later.
The installer is available only as a CI artifact. The Darwin ARM64 assets on
the releases page are the server and terminal client. Ask your operator
which desktop build matches their server, and see how
[development builds select compatible versions](../../desktop/README.md#server-compatibility-issue-946).

## Install

1. Download `unsigned-preview` from the [Conch CI run](https://github.com/njdaniel/conch/actions/workflows/ci.yml)
   you want to test. Unzip it and [verify the disk image](#verify-the-download).
2. Open the `.dmg` and drag **Conch** into **Applications**.
3. Open **Conch** from **Applications**. If macOS blocks it because it cannot
   verify the developer, close the alert. Go to **System Settings → Privacy &
   Security** and choose **Open Anyway** for Conch. Confirm in the next dialog.
4. Enter your server’s address and sign in.

## Verify the download

Use the artifact from the `desktop-macos` job of the Conch CI run you intend
to test. Confirm that the run belongs to `njdaniel/conch` and that its commit
matches the one you expect. In Terminal, check the unpacked image with
`hdiutil verify` followed by the `.dmg` filename. This checks disk image
integrity. The preview has no Developer ID signature or notarization ticket.
