GO      ?= go
# Override GNU Make's built-in LINT=lint; command-line overrides still work.
# Whatever LINT names must be the version in .golangci-lint-version, the one
# CI installs; scripts/lint-version.sh fails the lint target otherwise.
LINT    = golangci-lint

# Local builds say which commit they are (issue #425); release.yml stamps the
# tag instead. Outside a git checkout this is empty and the binary falls back
# to its embedded build info. Use this explicit stamp in linked worktrees:
# unstamped Go builds can read the containing main checkout's VCS metadata.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null)
LDFLAGS  = -X main.version=$(VERSION)

.PHONY: build test lint vet fmt fmt-check invisible-check actions-pinned livekit-pins release-no-cache ci-no-droplet-creds dev-artifacts-check ci-image-check go-test-timeout release-check docs-check quarantine-check merge-queue-test check schema-compat schema-ts emoji-catalog depgate go-scope deploy-test backup-pull-test agent-claim-test rust-check rust-build web-node web-check web-build web-embed build-web-embedded web-e2e web-e2e-heavy desktop-node desktop-check desktop-build desktop-deb desktop-deb-lifecycle desktop-smoke desktop-voice-it desktop-voice-e2e p3-local p3-reset hooks-install clean

build:
	$(GO) build ./...
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/conchd ./cmd/conchd
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/conch ./cmd/conch
	$(GO) build -o bin/conch-adapter ./cmd/conch-adapter
	$(GO) build -o bin/conch-bot ./cmd/conch-bot

test:
	$(GO) test ./...

lint:
	shellcheck -x ops/conch-staging scripts/conch-staging-test.sh
	@./scripts/lint-version.sh $(LINT)
	$(LINT) run

vet:
	$(GO) vet ./...

fmt:
	gofmt -w $$(git ls-files -co --exclude-standard '*.go')

fmt-check:
	@out=$$(gofmt -l $$(git ls-files -co --exclude-standard '*.go')); if [ -n "$$out" ]; then echo "gofmt needed on:"; echo "$$out"; exit 1; fi

check: fmt-check invisible-check actions-pinned livekit-pins release-no-cache ci-no-droplet-creds dev-artifacts-check ci-image-check go-test-timeout go-scope vet lint test schema-compat schema-ts emoji-catalog depgate deploy-test agent-claim-test docs-check rust-check release-check merge-queue-test web-check desktop-check
	$(MAKE) quarantine-check
	@echo 'check: not run here: the Windows part of e2e/gameipc (its tests, go vet and the linter for windows/amd64). The CI job gameipc-windows checks it (issue #3407).'

# The flake quarantine (issue #2367): ci/quarantine.yml's entries are well
# formed, name tests that exist, are at most 14 days old unless Nick waived
# them, and name open issues (checked with gh when it is signed in; without it
# that part is skipped and says so). The scripts' own tests run first, with a
# stubbed gh. The release skill runs the check as a precondition too.
# Desktop Vitest entries need desktop/node_modules from npm ci in desktop-check.
quarantine-check:
	./scripts/quarantine-test.sh
	./scripts/quarantine-check.sh

# ops/merge-queue.sh (issue #2368) against a stubbed gh: merges only a tested
# head, never re-runs a job, reports approval-path PRs without merging them.
merge-queue-test:
	bash ./ops/merge-queue-test.sh

# The release versions kept by hand agree (issue #2344): voice/Cargo.toml's
# workspace version is the newest CHANGELOG release, and desktop/build/compat.json
# follows its rule (scripts/release-version-check.sh says which). The test runs
# scripts/release-prep.sh on a copy of voice/, so it needs cargo and the
# workspace's dependencies in cargo's cache: it comes after rust-check, which
# fills that cache. CI runs the two scripts directly: the check in the check
# job, the test in the rust job after rust-check (.github/workflows/ci.yml).
release-check:
	./scripts/release-version-test.sh
	./scripts/release-version-check.sh

# Offline documentation freshness and its fixtures (issue #2758).
# The CI check job collects results from separate language jobs and runs this
# lightweight leg on every change, including documentation-only changes.
docs-check:
	./scripts/docs-check-test.sh
	@./scripts/docs-check.sh || { echo 'Fix the documentation findings above. For a genuinely historical release claim or link, use <!-- docs-check: historical --> as described in docs/maintaining-docs.md.' >&2; exit 1; }

# Every `uses:` in .github/workflows is a full commit SHA with its tag in a
# trailing comment (issue #2346): a moved upstream tag cannot change what our
# jobs run. The script's own test, with deliberately unpinned fixtures, runs
# first. CI runs the same two in the check job.
actions-pinned:
	./scripts/actions-pinned-check-test.sh
	./scripts/actions-pinned-check.sh

# Every place that names the LiveKit server image names the one the tests run
# (issue #3412): the unit, the manual, the runbook and each suite. The
# script's own test runs first. CI runs the same two in the check job.
livekit-pins:
	./scripts/livekit-pins-check-test.sh
	./scripts/livekit-pins-check.sh

# Release jobs cannot restore Actions caches (#2356). CI runs these same
# scripts in its check job.
release-no-cache:
	./scripts/release-no-cache-check-test.sh
	./scripts/release-no-cache-check.sh

# GitHub Actions may see only the three Android signing secrets.
ci-no-droplet-creds:
	./scripts/ci-no-droplet-creds.sh --self-test
	./scripts/ci-no-droplet-creds.sh

dev-artifacts-check:
	./scripts/dev-artifacts-check.sh
	./scripts/dev-artifacts-check.sh --self-test

# The CI image publisher's trust boundary and negative fixtures (#2519), and
# its check on GHCR's upload location (#2626).
ci-image-check:
	./scripts/ci-image-upload-location-test.sh
	./scripts/ci-image-workflow-check.sh
	./scripts/ci-image-workflow-check.sh --self-test

# Every workflow job's go test -timeout runs out before the job's own limit, so
# a hanging test is named (issue #3636).
go-test-timeout:
	./scripts/go-test-timeout-check-test.sh
	./scripts/go-test-timeout-check.sh

# Real local Git remotes and mocked gh/model calls; no network or AI account.
# ops/worktree-gc.sh (issue #2355) is tested the same way, with a stubbed gh.
agent-claim-test:
	bash ./scripts/issue-claim-test.sh
	bash ./scripts/worktree-gc-test.sh

# No tracked text file may hold a bidi control, a line or paragraph separator
# or a control character other than tab, LF and CR (issue #244). The script's
# own test runs first, so a check that has stopped checking fails here too.
# The Android device run sheet's row IDs are checked against the mobile
# capability matrix here too (issue #2008), the same way. So is the CI apt
# helper's retry logic, with stubs (issue #2342).
# The required check's verdict table is tested here too (issue #2369).
# The desktop .deb comparison-base test uses a stubbed gh too (issue #2392),
# and so does the test of when main reuses a pull request's run (issue #3571).
# The mobile spike retry test feeds canned tool output (issue #2455).
invisible-check:
	./scripts/invisible-chars-test.sh
	./scripts/invisible-chars.sh
	./scripts/ci-docs-only-test.sh
	./scripts/ci-deb-touched-test.sh
	./scripts/ci-same-tree-test.sh
	./scripts/web-e2e-part-test.sh
	./scripts/ci-gate-verdict-test.sh
	./scripts/ci-apt-test.sh
	./scripts/ci-mobile-retry-test.sh
	./scripts/mobile-rows-check-test.sh
	./scripts/mobile-rows-check.sh
	python3 ./scripts/linux-mic-capture-status-test.py

# The Rust voice client under voice/ (ADR-006): fmt, clippy, tests, the
# dependency gate and cargo-deny, with the pinned toolchain. Fetch that once
# with scripts/voice-toolchain.sh; without it this fails, it does not skip.
rust-check:
	./scripts/rust-check.sh

# Builds bin/conch-voice. Not part of `build`: conchd and conch need no Rust.
rust-build:
	@mkdir -p bin
	bash -c '. ./scripts/voice-env.sh && cd voice && cargo build --locked --release && cp target/release/conch-voice ../bin/conch-voice'

# The web client under web/ (ADR-007): the gates' own tests, the dependency
# and licence gates (before anything is downloaded), then typecheck, lint and
# unit tests. Only `npm ci` installs, from the committed lockfile. It needs the
# Node web/.nvmrc pins; without it this fails and names that version, it does
# not skip. It downloads no browser.
WEB_NODE = $(shell cat web/.nvmrc)
# When nvm has the pinned Node, the web targets use it, whatever node a shell
# profile puts first on PATH; otherwise the node on PATH, checked below.
WEB_NODE_BIN = $(HOME)/.nvm/versions/node/v$(WEB_NODE)/bin
web-node web-check web-build web-embed web-e2e: export PATH := $(if $(wildcard $(WEB_NODE_BIN)/node),$(WEB_NODE_BIN):)$(PATH)

web-node:
	@v=$$(node --version 2>/dev/null) || { echo "web: FAIL: Node.js is not installed; install Node $(WEB_NODE) (web/.nvmrc)"; exit 1; }; \
	if [ "$$v" != "v$(WEB_NODE)" ]; then echo "web: FAIL: Node $$v is installed; install Node $(WEB_NODE) (web/.nvmrc)"; exit 1; fi

web-check: web-node
	./scripts/web-gates-test.sh
	./scripts/pwa-manifest-check-test.sh
	./scripts/web-depgate.sh
	./scripts/web-licences.sh
	cd web && npm ci --no-audit
	cd web && npm run typecheck
	cd web && npm run lint
	cd web && npm test

# The browser suite (issue #285, Playwright, Chromium only): the web client in a
# real browser against the fixture community of e2e/p3-local. It is not part of
# `make check`, which needs no browser. The browser is the one Playwright's own
# version pins; fetch it once with `cd web && npx playwright install chromium`
# (CI installs its system packages with scripts/ci-apt.sh playwright-deps,
# which needs root; do not here). The suite starts and removes its own server
# and root, and leaves nothing running.
# E2E_ARGS goes to Playwright as is: CI runs a part of the spec files in each
# of five jobs (#1290, #1305, #3907), which scripts/web-e2e-part.sh names. Empty
# locally.
E2E_ARGS ?=

web-e2e: web-node
	cd web && npm ci --no-audit
	@cd web && node --input-type=module -e "import { chromium } from '@playwright/test'; import { existsSync } from 'node:fs'; if (!existsSync(chromium.executablePath())) { console.error('web-e2e: FAIL: the browser Playwright pins is not installed; run: cd web && npx playwright install chromium'); process.exit(1); }"
	cd web && npm run e2e -- $(E2E_ARGS)

# The tests tagged @heavy, which the pull request lane skips (issue #1613,
# docs/testing.md). A thin wrapper over web-e2e; the nightly workflow
# .github/workflows/e2e-heavy.yml runs the same arguments. A caller's E2E_ARGS
# is appended, not replaced: make web-e2e-heavy E2E_ARGS=--headed.
web-e2e-heavy:
	$(MAKE) web-e2e E2E_ARGS="--grep @heavy --pass-with-no-tests $(E2E_ARGS)"

# The desktop shell under desktop/ (issue #940, ADR-007, linux-desktop.md): an
# Electron app that serves the web client from packaged files. desktop-check
# runs the repository's gates for it (the fetch script's test, the lint rules,
# the dependency and licence gates), then npm ci, typecheck, lint and unit
# tests. It downloads no Electron binary and needs no display. Only `npm ci`
# installs, from the committed lockfile. It needs the Node desktop/.nvmrc pins;
# without it this fails and names that version, it does not skip.
DESKTOP_NODE = $(shell cat desktop/.nvmrc)
DESKTOP_NODE_BIN = $(HOME)/.nvm/versions/node/v$(DESKTOP_NODE)/bin
desktop-node desktop-check desktop-build desktop-deb desktop-smoke desktop-voice-it desktop-voice-e2e quarantine-check: export PATH := $(if $(wildcard $(DESKTOP_NODE_BIN)/node),$(DESKTOP_NODE_BIN):)$(PATH)

desktop-node:
	@v=$$(node --version 2>/dev/null) || { echo "desktop: FAIL: Node.js is not installed; install Node $(DESKTOP_NODE) (desktop/.nvmrc)"; exit 1; }; \
	if [ "$$v" != "v$(DESKTOP_NODE)" ]; then echo "desktop: FAIL: Node $$v is installed; install Node $(DESKTOP_NODE) (desktop/.nvmrc)"; exit 1; fi

desktop-check: desktop-node
	./scripts/desktop-electron-test.sh
	./scripts/desktop-lint-test.sh
	./scripts/desktop-voice-helper-test.sh
	./scripts/test-desktop-launch-linux-dev.sh
	./scripts/desktop-version-test.sh
	./scripts/release-ancestry-guard-test.sh
	./scripts/desktop-release-guard-test.sh
	./scripts/desktop-deb-test.sh
	./scripts/desktop-lint.sh
	./scripts/web-depgate.sh desktop
	./scripts/web-licences.sh desktop/package-lock.json desktop/licences-allowlist.txt
	cd desktop && npm ci --no-audit
	cd desktop && npm run typecheck
	cd desktop && npm run lint
	cd desktop && npm test

# The unpacked Linux app, desktop/dist/linux-unpacked/. Fetches the pinned
# Electron into ~/.cache/conch/electron once (scripts/desktop-electron.sh checks its
# SHA-256 twice) and builds web/ for it without touching web/dist. It also
# copies bin/conch-voice (`make rust-build`, or CONCH_VOICE_BIN) to
# resources/conch-voice and says whether it did; DESKTOP_REQUIRE_VOICE=1 fails
# without one (#1377). Not part of `make check`.
desktop-build: desktop-node
	./scripts/desktop-build.sh

# The x86_64 .deb of that app (issue #1597): desktop/dist/conch-desktop_<version>_amd64.deb.
# It builds the app in release mode (the voice helper is required: make
# rust-build first), packs it with scripts/desktop-deb.sh and checks the result
# with scripts/desktop-deb-test.sh. CONCH_RELEASE_VERSION=v0.1.0-alpha.18 makes it
# the release package; unset, it is a development one. Needs dpkg-dev; installs
# nothing and needs no root. Not part of `make check`.
desktop-deb: desktop-node
	DESKTOP_REQUIRE_VOICE=1 ./scripts/desktop-build.sh
	./scripts/desktop-deb.sh
	./scripts/desktop-deb-test.sh desktop/dist/conch-desktop_*_amd64.deb

# Installs, upgrades, removes and purges the .deb in a clean ubuntu:24.04
# container (issue #1599). With no argument it builds two fixture packages;
# `make desktop-deb-lifecycle DEB_OLD=a.deb DEB_NEW=b.deb` uses real ones (NEW
# a higher version). Needs Docker and network (apt fetches the Depends). Without
# Docker it says SKIPPED and why; with CI set it fails. Never runs the app.
# Not part of `make check`.
desktop-deb-lifecycle:
	./scripts/desktop-deb-lifecycle.sh $(if $(DEB_OLD)$(DEB_NEW),"$(DEB_OLD)" "$(DEB_NEW)")

# The packaged smoke test: drives the built app over Chromium's remote-debugging
# port (desktop/tests/smoke/launch.ts says why). Needs a display: CI runs it
# under xvfb-run; CONCH_SMOKE_HEADLESS=1 uses Chromium's headless Ozone
# platform where there is no X server. Not part of `make check`.
desktop-smoke: desktop-node
	cd desktop && npm ci --no-audit
	cd desktop && npm run smoke

# The voice supervisor with the real conch-voice (issue #948): a stub conchd
# on loopback, no audio device. Builds bin/conch-voice with rust-build unless
# CONCH_VOICE_BIN names a binary already built (CI uses the one rust-check's
# cargo test built). Not part of check; CI runs it after desktop-check. With
# CI set, a missing binary fails rather than skips.
desktop-voice-it: desktop-node
	@if [ -z "$$CONCH_VOICE_BIN" ]; then $(MAKE) rust-build; fi
	cd desktop && npm ci --no-audit
	cd desktop && npm run test:integration

# The live same-machine voice test (issue #1383, D3-12 of #771): the desktop's
# VoiceService and Supervisor drive the real conch-voice into the pinned
# LiveKit (Docker), with a second principal listening through a counting
# sink and synthetic input only (a tone, a named pipe of key records). The Go
# program e2e/desktop-voice is the world and runs desktop/tests/e2e under
# Vitest. Builds conch-voice with the pinned toolchain unless CONCH_VOICE_BIN
# names one, and the web client (web-build) that conchd serves to the browser
# principal of the screen companion's test (issue #1583, D4-06; the browser the
# test drives is the one Playwright pins: `npx playwright install chromium`).
# It also typechecks and lints tests/e2e first: that project resolves livekit-client and
# react from web/node_modules, so it lives here, not in desktop-check, which
# needs nothing from web. Not part of check. Without
# Docker or the toolchain it says SKIPPED and why; with CI set, it fails
# instead.
desktop-voice-e2e: desktop-node web-build
	cd desktop && npm ci --no-audit
	cd desktop && npm run typecheck:e2e
	cd desktop && npm run lint:e2e
	$(GO) run ./e2e/desktop-voice

# The P3 local prototype (issue #283, docs/p3-walkthrough.md): p3-local builds
# the binaries and the web client, starts a disposable conchd, creates the test
# community and prints one command per participant, leaving it running;
# p3-reset stops it and removes everything it made. Neither touches
# ~/.config/conch.
p3-local:
	$(GO) run ./e2e/p3-local --keep

p3-reset:
	$(GO) run ./e2e/p3-local --reset

# Builds web/dist, which `conchd serve --web-dir web/dist` serves at /app/.
# Not part of `build`: conchd and conch need no Node.
web-build: web-node
	cd web && npm ci --no-audit && npm run build
	node scripts/pwa-manifest-check.mjs

# Copies the build into internal/web/dist, which a conchd built with
# -tags conchweb embeds. internal/web/dist is git-ignored. Not part of `build`.
web-embed: web-build
	rm -rf internal/web/dist
	mkdir -p internal/web
	cp -r web/dist internal/web/dist

# bin/conchd with the web client inside it, served at /app/ with no --web-dir.
# It needs Node (web-build); `make build` does not. Without the tag a binary
# has no client, and with the tag but no internal/web/dist the compile fails,
# which is intended.
build-web-embedded: web-embed
	$(GO) build -tags conchweb -ldflags "$(LDFLAGS)" -o bin/conchd ./cmd/conchd

schema-compat:
	./scripts/schema-compat.sh

# The web client's wire types are generated from pkg/schema by
# `go generate ./pkg/schema` (issue #348); this fails when the committed
# web/src/schema/generated*.ts differ from what that writes. Go only, no Node.
# The script's own test runs first. The Android spike's verbatim copy of
# those files is checked against them too (issue #1719).
schema-ts:
	./scripts/schema-ts-check-test.sh
	./scripts/schema-ts-check.sh
	./scripts/spike-schema-check-test.sh
	./scripts/spike-schema-check.sh

# The emoji catalog is generated from the vendored third_party/unicode/
# emoji-test.txt by `go generate ./pkg/schema` (issue #953): the vendored file
# must match its pinned hash, and scripts/emoji-update.sh, the one way it
# changes, must refuse a hash mismatch. Drift of the generated outputs fails
# in `go test ./cmd/emoji-gen`, which `test` runs.
emoji-catalog:
	./scripts/emoji-update-test.sh

depgate:
	./scripts/depgate.sh

# go ./... stays out of the Node projects web/ and desktop/, whose
# node_modules can ship Go source (issue #954).
go-scope:
	./scripts/go-scope.sh

# The deployment files in ops/deploy (issue #435): shellcheck, systemd-analyze
# verify, and the backup, restore, upgrade and rollback scripts run against a
# real conchd. Needs no droplet. sqlite3 is a host prerequisite of the scripts.
# ops/backup-pull.sh (issue #2366) against a stand-in droplet; needs rsync.
# Also the Android release checks that release.yml runs (issue #2348): the
# certificate check with a stub apksigner, and the environment guard on API
# fixtures.
deploy-test:
	./scripts/deploy-scripts-test.sh
	$(MAKE) backup-pull-test
	./scripts/android-release-cert-check-test.sh
	./scripts/android-release-env-check-test.sh

backup-pull-test:
	./scripts/backup-pull-test.sh

hooks-install:
	git config core.hooksPath .githooks
	@echo "git hooks installed (.githooks)"

clean:
	rm -rf bin/ voice/target/
