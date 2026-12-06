# Image-only pins for linux/amd64. Nick signs off on each new pin before the
# first build or a rotation (2026-12-05 values: see PR description for how
# each was cross-checked). Voice and Electron use their existing pins in scripts/.
# shellcheck shell=bash
# moby/buildkit v0.35.1, multi-arch index digest.
CONCH_CI_BUILDKIT_IMAGE=moby/buildkit@sha256:baf6138eb8c37644800c7c913fba051e840ebb9ba13eaf92d92ef9a1712d0b4c
# The standalone Rust distribution bootstraps cargo, rustc, rustfmt and clippy
# without rustup fetching a toolchain after its own installer has been checked.
CONCH_CI_RUST_VERSION=1.96.1
CONCH_CI_RUST_SHA256=d29ccb1559a177c4e72291f6e5f629de7fe8885e7521ca47802627544b121e95
# All five hashes below are for the downloads used by Playwright 1.61.0 on
# Ubuntu 24.04 x64. If the lock changes, review the pins together.
CONCH_CI_PLAYWRIGHT_VERSION=1.61.0
CONCH_CI_PLAYWRIGHT_CORE_SHA256=b5ab14f09f3aaacdedbc2cb1431b0552cec8995fba35d841779a4ed535ce0200
CONCH_CI_CHROMIUM_SHA256=13113b963ac22fffdad898a677591028e4397c46c1daa9e61811258eed6e35b5
CONCH_CI_CHROMIUM_HEADLESS_SHELL_SHA256=410c9407d5de3fea80d9398666be06f2aa09154a3fa7b327dc254e336bb4c4b7
CONCH_CI_FIREFOX_SHA256=8f3c97b95caf84cec1e83acdbee5079156cce338fc21bf2f4bc6afe3eec616c0
CONCH_CI_FFMPEG_SHA256=ebc74fc5b94830176a3c2914ae96bd8bc7f6a91f4f33890230f84a172ee61ccc
