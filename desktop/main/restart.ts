// The restart both "Restart" actions use (the update notice, #1600, and the
// keyring one, #2258). Input: whether the app is already quitting, Electron's
// relaunch and its quit. Output: one function. Owns: the order and the guard.
//
// relaunch() only schedules a new process for when this one exits, and quit()
// goes through before-quit, which stops close-to-tray from turning the close
// into a hide. Once quitting, a second click does neither, so one restart never
// schedules two new processes.
export function restarter(deps: { readonly quitting: () => boolean; readonly relaunch: () => void; readonly quit: () => void }): () => void {
  return () => {
    if (deps.quitting()) return;
    deps.relaunch();
    deps.quit();
  };
}
