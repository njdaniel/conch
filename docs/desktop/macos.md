# Conch unsigned macOS preview

The preview runs on Apple silicon with macOS 15 or later. The Mac installer
is available as a CI artifact. Ask your server’s operator which preview is
compatible with their server.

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
