// The one place the desktop adapter reads window.conchDesktop, the object the
// preload exposes (./bridge types it). It is absent outside the desktop shell.
import type { ConchDesktopBridge, DesktopDiagnosticsBridge, DesktopInviteBridge, DesktopProfilesEventsBridge, DesktopSettingsBridge, DesktopUpgradeBridge, DesktopVoiceBridge } from './bridge';

export function bridge(): ConchDesktopBridge | undefined {
  return window.conchDesktop;
}

// The bridge with main's word that the profiles changed (issue #3444), which
// a fake, or a main older than that, need not have.
export function profilesBridge(): (ConchDesktopBridge & Partial<DesktopProfilesEventsBridge>) | undefined {
  return window.conchDesktop;
}

// The bridge with its invite family (issue #1591), which a fake need not have.
export function inviteBridge(): (ConchDesktopBridge & Partial<DesktopInviteBridge>) | undefined {
  return window.conchDesktop;
}

// The app's own settings (issue #1587): present when the preload exposes them.
export function settingsBridge(): Partial<DesktopSettingsBridge> | undefined {
  return window.conchDesktop;
}

export function voiceDiagnosticBridge(): Partial<Pick<DesktopVoiceBridge, 'reportVoiceDiagnostic'>> | undefined {
  return window.conchDesktop;
}

// A newer desktop release (issue #2905): present when the preload exposes it.
export function upgradeBridge(): Partial<DesktopUpgradeBridge> | undefined {
  return window.conchDesktop;
}

// The diagnostics bundle (issue #2084): present when the preload exposes it.
export function diagnosticsBridge(): Partial<DesktopDiagnosticsBridge> | undefined {
  return window.conchDesktop;
}


export function privateCallBridge(): DesktopVoiceBridge['privateCall'] | undefined {
  return window.conchDesktop?.privateCall;
}
