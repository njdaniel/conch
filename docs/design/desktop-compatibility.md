# Desktop compatibility pause

Issue #2580. Alpha reports `v0.1.0-alpha.27`, a version the desktop app hasn’t been tested with. Alpha was saved after Workshop and is the current server.

| Severity | Finding | Change |
| --- | --- | --- |
| S1 | At 360 × 480, Alpha’s row starts below the viewport. The banner says nothing was signed in even when the app has a sealed sign-in. | Alpha’s row comes first and contains both versions, the next step and **Check again**. The row describes what happens to a saved sign-in. |
| S2 | The add-server and invite forms compete with the paused server for attention. | **Add a server or open an invite** expands the fields. An incoming invite opens the disclosure automatically. |

The renderer receives the profile’s account name, which can persist after sign-out. The message about saved sign-ins is conditional because the current desktop bridge does not report whether a sealed credential exists.

| Build | 1215 × 900 | 360 × 480 (minimum desktop window) |
| --- | --- | --- |
| Test build, before | [Desktop](desktop-compatibility/before-desktop.png) | [Minimum](desktop-compatibility/before-minimum.png) |
| Test build, after | [Desktop](desktop-compatibility/after-desktop.png) | [Minimum](desktop-compatibility/after-minimum.png) |
| Release build copy, after | [Desktop](desktop-compatibility/after-desktop-release.png) | [Minimum](desktop-compatibility/after-minimum-release.png) |

Playwright Chromium rendered the production desktop web assets with the same desktop-bridge fixture before and after. Electron startup in this sandbox fails when Chromium tries to open a Unix socket. The captures cover renderer layout and copy, and the release capture uses a release-version value in the fixture.
