import { Component, useLayoutEffect, useRef, type ReactNode } from 'react';
import { PageRecovery } from './pageRecovery';
import { renderErrorName } from './renderError';
import { VoiceKeepAliveBar, type VoiceForRecovery } from './VoiceKeepAliveBar';
import './page-error.css';

interface RecoveryProps {
  readonly browser: boolean;
  readonly voice?: VoiceForRecovery;
}

interface EndedMedia {
  readonly screenShare: boolean;
  readonly privateCall: boolean;
}

interface RecoveryState {
  readonly errorName: string | null;
  readonly crashes: number;
  readonly ended: EndedMedia | null;
}

export class PageErrorBoundary extends Component<RecoveryProps & { readonly children: ReactNode }, RecoveryState, EndedMedia | null> {
  override state: RecoveryState = { errorName: null, crashes: 0, ended: null };

  private sharing: (() => boolean) | null = null;
  private recovery = {
    ready: () => { this.setState((state) => state.crashes === 0 ? null : { crashes: 0 }); },
    watchScreenShare: (sharing: () => boolean) => {
      this.sharing = sharing;
      return () => { this.sharing = null; };
    },
  };

  static getDerivedStateFromError(error: unknown) {
    return { errorName: renderErrorName(error) };
  }

  // Read the old page's media before React runs its cleanup.
  override getSnapshotBeforeUpdate(_props: RecoveryProps, previous: RecoveryState): EndedMedia | null {
    if (this.props.browser || previous.errorName !== null || this.state.errorName === null) return null;
    const voice = this.props.voice?.snapshot();
    const screenShare = this.sharing?.() === true;
    const privateCall = voice?.call !== undefined && voice.status === 'running' && voice.helper?.phase === 'connected';
    return screenShare || privateCall ? { screenShare, privateCall } : null;
  }

  override componentDidUpdate(_props: RecoveryProps, _previous: RecoveryState, ended: EndedMedia | null): void {
    if (ended !== null) this.setState({ ended });
  }

  override componentDidCatch(): void {
    if (!this.props.browser) this.setState((state) => ({ crashes: state.crashes + 1 }));
  }

  private reload = () => {
    if (this.props.browser) {
      // Reload only when the person clicks Reload page (issue #3423).
      window.location.reload();
      return;
    }
    // The desktop only allows navigation to its start page. Remount the
    // shell here so the channel address and main process stay in place.
    this.setState({ errorName: null, ended: null });
  };

  override render(): ReactNode {
    const { errorName, crashes, ended } = this.state;
    return errorName === null
      ? <PageRecovery.Provider value={this.props.browser ? null : this.recovery}>{this.props.children}</PageRecovery.Provider>
      : <RecoveryPage browser={this.props.browser} voice={this.props.voice} onReload={this.reload} errorName={errorName} crashes={crashes} ended={ended} />;
  }
}

function RecoveryPage({ browser, voice, onReload, errorName, crashes, ended }: RecoveryProps & {
  readonly onReload: () => void;
  readonly errorName: string;
  readonly crashes: number;
  readonly ended: EndedMedia | null;
}) {
  const heading = useRef<HTMLHeadingElement>(null);
  const reload = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    heading.current?.focus();
  }, [crashes]);

  return (
    <main className="page-error" aria-labelledby="page-error-heading">
      <div className="signin">
        <h1 id="page-error-heading" ref={heading} tabIndex={-1}>Something went wrong</h1>
        <p>Reload the page to carry on. If you were signed in, you stay signed in.</p>
        {browser ? <p>If you were in a call, you left it.</p> : null}
        {!browser && crashes > 1 ? <p>If this keeps happening, quit and reopen Conch.</p> : null}
        {ended?.screenShare ? <p>Your screen share ended.</p> : null}
        {ended?.privateCall ? <p>You left your private call.</p> : null}
        <VoiceKeepAliveBar voice={voice} onLeft={() => reload.current?.focus()} />
        <div className="actions">
          <button type="button" className="primary" ref={reload} onClick={onReload}>Reload page</button>
        </div>
        <p><small>Error name: {errorName}</small></p>
      </div>
    </main>
  );
}
