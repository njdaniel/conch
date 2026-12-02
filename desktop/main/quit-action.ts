// The "Quit Conch" action offered when this process cannot use the keyring
// (#2258). Input: whether the app is already quitting and Electron's quit.
// Output: one function. Owns: the guard.
//
// Electron selects its safeStorage backend once per process, so the person
// unlocks their keyring and opens Conch again. The app does not relaunch
// itself: app.relaunch() needs a helper process that does not start under a
// setuid chrome-sandbox. quit() goes through before-quit, the normal teardown,
// which also stops close-to-tray from turning the quit into a hide. Once
// quitting, a second click does nothing.
export function quitter(deps: { readonly quitting: () => boolean; readonly quit: () => void }): () => void {
  return () => {
    if (deps.quitting()) return;
    deps.quit();
  };
}
