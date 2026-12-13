import { useEffect, useState, type ReactNode } from 'react';
import * as api from './api';
import { platform } from './platform';

// What a temporary server says of itself, fixed and with no dismiss
// (ADR-011 item 2.3).
export const temporaryLine = 'Temporary server: no backups, and it may be removed. Don’t keep anything here you need.';

// The version of the conchd serving this page, which testers quote when they
// report a problem, and on a temporary server the line above. It says nothing
// until the server has answered, and nothing if it never does: the page works
// without it. With className it renders as its own paragraph, and renders no
// empty paragraph when there is nothing. /healthz says whether the server is
// temporary (the sign-in page); the lobby shows it from whoami instead.
export function TemporaryBanner() {
  return (
    <p className="notice temporary-banner" role="note">
      {temporaryLine}
    </p>
  );
}

export function useServerHealth(enabled = true): api.ServerHealth | null {
  const [health, setHealth] = useState<api.ServerHealth | null>(null);
  useEffect(() => {
    if (!enabled) return;
    let live = true;
    void api.serverHealth().then((h) => {
      if (live) setHealth(h);
    });
    return () => {
      live = false;
    };
  }, [enabled]);
  return health;
}

// quiet leaves the banner to the caller, which shows it where it is seen (the
// lobby shows it outside the Settings drawer).
// beforeVersion lets the sign-in page use the same health response for its
// download link.
// Settings supplies its own health response for both the download link and version.
export function ServerVersion({ className, quiet = false, beforeVersion, health: suppliedHealth }: {
  className?: string;
  quiet?: boolean;
  beforeVersion?: (health: api.ServerHealth) => ReactNode;
  health?: api.ServerHealth | null;
} = {}) {
  const fetchedHealth = useServerHealth(suppliedHealth === undefined);
  const health = suppliedHealth === undefined ? fetchedHealth : suppliedHealth;
  // The desktop app's own version, beside the server's; the browser has none.
  const [app, setApp] = useState<string | null>(null);
  useEffect(() => {
    let live = true;
    void platform.services.appVersion?.().then((v) => {
      if (live) setApp(v);
    });
    return () => {
      live = false;
    };
  }, []);
  const banner = health?.temporary && !quiet ? <TemporaryBanner /> : null;
  const version = health?.version ?? null;
  const shown = version === null || version === '' ? null : version;
  const text =
    shown === null && app === null ? null : (
      <span className="version">
        {shown === null ? null : (
          <>
            Version <code>{shown}</code>
          </>
        )}
        {shown !== null && app !== null ? ' · ' : null}
        {app === null ? null : (
          <>
            App <code>{app}</code>
          </>
        )}
      </span>
    );
  return (
    <>
      {health === null ? null : beforeVersion?.(health)}
      {className !== undefined && text !== null ? <p className={className}>{text}</p> : text}
      {banner}
    </>
  );
}
