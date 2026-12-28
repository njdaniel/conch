import { Fragment, StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './App';
import { PageErrorBoundary } from './PageErrorBoundary';
import { UpdateNotice } from './UpdateNotice';
import { platform } from './platform';
import { applyAppearance, defaultAppearance } from './appearance';
import { reportRenderError } from './renderError';
import './app.css';

const root = document.getElementById('root');
if (root === null) {
  throw new Error('index.html has no #root element');
}

// conchd serves the page on its own origin, so the page's origin is the
// server's. The desktop shell has no server of its own: its Shell asks which
// one first, and the origin is read once that is known.
function Client() {
  return (
    <>
      <UpdateNotice />
      <App origin={platform.services.origin()} />
    </>
  );
}

const Shell = platform.Shell ?? Fragment;

applyAppearance(defaultAppearance);
// Report only the error name in production. React's default logs can contain page text.
createRoot(root, import.meta.env.DEV ? undefined : {
  onCaughtError: reportRenderError,
  onUncaughtError: reportRenderError,
  onRecoverableError: reportRenderError,
}).render(
  <StrictMode>
    <PageErrorBoundary voice={platform.nativeVoice} browser={platform.name === 'browser'}>
      <Shell>
        <Client />
      </Shell>
    </PageErrorBoundary>
  </StrictMode>,
);
