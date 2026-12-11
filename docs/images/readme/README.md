# README screenshots

Captured from the released tag **v0.1.0-alpha.30**, dark theme, by the `readme`
flow of the ui-pass capture (`web/e2e/ui-pass/capture.ui.ts`). The demo
community is made up: people Maya, Theo, Priya and Sam, the channels
`#squad-voice`, `#general` and `#release`, and an agent, `release-bot`. A real
conchd and a real LiveKit serve it; the shared screen is a route-planning
picture drawn on a canvas (the browser's own fake source is a green test
pattern). Nothing is hidden with injected CSS.

| Image | Size | Shows |
|---|---|---|
| `readme-hero.png` | 1440x900 | Desktop: channel chat, three people in voice, Priya live with a screen on offer |
| `readme-watching.png` | 1440x900 | Desktop: watching Priya's shared screen at 1280x720 |
| `readme-agent.png` | 1440x900 | `release-bot` posting a status in `#release` among people |
| `readme-phone-chat-voice.png` | 390x844 (2x) | Phone: channel chat while in voice |
| `readme-phone-voice.png` | 390x844 (2x) | Phone: voice view while watching a share |

## Regenerate

Check out the release tag in a worktree (with the current `web/e2e/ui-pass`
harness copied in), then from its `web/`:

```sh
source ~/.nvm/nvm.sh && nvm use && npm ci --no-audit && npx playwright install chromium
CONCH_UI_FLOWS=readme CONCH_UI_OUT=<dir> GOFLAGS=-buildvcs=false conch-headless npm run e2e -- -c playwright.ui-pass.config.ts
```

It needs Docker (the pinned LiveKit image) and `conch-headless`, and never runs
in CI. The shots are `<dir>/readme-*.png`; `readme-manifest.json` lists them and
any step that failed. Set `CONCH_README_JPEG=readme-hero,readme-watching` to
save those as quality-85 JPEGs if a PNG grows past 400 KB (none does today).
Copy the chosen images here and update the tag above.

The flow still captures `readme-hero-compact.png` and `readme-desktop-app.png`.
The latter shows the desktop layout in a browser, with `http://localhost`
reached through a browser resolver rule.

The flow also captures `readme-dm.png` and `readme-phone-dm.png`. The README
will show the restyled DM view with the next release. That restyle is on
`main` (#2686/#2720).
