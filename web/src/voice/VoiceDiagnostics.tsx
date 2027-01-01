// The same disclosure in the browser and desktop Voice options. It sits in the
// options' Voice diagnostics section, so it adds no line to the voice strip;
// open, its readout takes the section's full width. Closing it unmounts the
// reader, so it keeps neither a timer nor any previous samples. Out of sight
// (useInSight) it stays mounted, and stops and forgets all the same.
import { useContext, useEffect, useId, useState, useSyncExternalStore, type ReactNode } from 'react';
import { usePhone, VoiceSheet } from '../phone';
import type { VoiceClient } from './connection';
import type { NativeVoice } from '../platform/types';
import { sampleEveryMs, startDiagnostics, type CallQuality, type Diagnostics } from './stats';

interface NamedParticipant {
  readonly principal: number;
  readonly name: string;
}

interface Props {
  readonly client: Pick<VoiceClient, 'diagnosticsSources'> | undefined;
  readonly participants?: readonly NamedParticipant[];
  readonly sharing: boolean;
  readonly watched: readonly NamedParticipant[];
  // Whether the Voice options around the diagnostics are open and drawn:
  // closed, they stay mounted but hidden (issue #3776).
  readonly shown: boolean;
  readonly desktop?: boolean;
  // The desktop's call, which its voice helper measures (issue #2826).
  readonly helper?: HelperCall;
}

export interface HelperCall {
  readonly source: Pick<NativeVoice, 'callQuality'>;
  // Which helper it is: a new one is asked again whatever the last one said.
  readonly generation: number;
}

const watchPage = (changed: () => void) => {
  document.addEventListener('visibilitychange', changed);
  return () => { document.removeEventListener('visibilitychange', changed); };
};

// Whether anybody can see the numbers. Nothing is measured otherwise, and what
// was measured before is no start for a loss: that would count over the time
// nobody looked.
function useInSight(shown: boolean): boolean {
  const phone = usePhone();
  // Settings or another modal over the options: on a phone it covers them. On
  // a wide window they stay in view beside it.
  const { behind } = useContext(VoiceSheet);
  // Another tab, or a window that is minimised or hidden, as far as the
  // browser or the desktop says.
  const visible = useSyncExternalStore(watchPage, () => document.visibilityState !== 'hidden');
  return shown && visible && !(phone && behind);
}

// 'waiting' until the first answer. 'unsupported': an older helper or app,
// which is not asked again.
type HelperNumbers = 'waiting' | 'unsupported' | ReadonlyMap<number, CallQuality>;

const noNumbers: ReadonlyMap<number, CallQuality> = new Map();

// The browser reads its own connection (startDiagnostics); the desktop's is in
// the voice helper, asked at the same rate and only while it is in sight.
function useHelperNumbers(helper: HelperCall | undefined, inSight: boolean): HelperNumbers {
  const [numbers, setNumbers] = useState<HelperNumbers>('waiting');
  const ask = helper?.source.callQuality;
  // Another helper, or in sight again: what the last answers said is over.
  const asked = `${String(helper?.generation ?? 0)} ${String(inSight)}`;
  const [answered, setAnswered] = useState(asked);
  if (answered !== asked) {
    setAnswered(asked);
    setNumbers('waiting');
  }
  useEffect(() => {
    if (ask === undefined || !inSight) return;
    let stopped = false;
    let pending = false;
    // The helper remembers its last reading for five seconds, so the loss in
    // the first answer can be over a time nobody looked: it is not shown.
    let first = true;
    const stop = () => {
      stopped = true;
      clearInterval(timer);
    };
    const tick = async () => {
      if (pending) return;
      pending = true;
      const result = await ask();
      pending = false;
      if (stopped) return;
      if (!result.ok && result.error === 'unsupported') stop();
      // A failed read leaves no numbers standing, as in the browser.
      if (result.ok) {
        const since = !first;
        first = false;
        setNumbers(new Map(result.people.map(({ principal, lossPercent, jitterMs, rttMs }) => [principal, { lossPercent: since ? lossPercent : undefined, jitterMs, rttMs }])));
      } else setNumbers(result.error === 'unsupported' ? 'unsupported' : noNumbers);
    };
    const timer = setInterval(() => { void tick(); }, sampleEveryMs);
    void tick();
    return stop;
  }, [ask, inSight, asked]);
  return ask === undefined ? 'unsupported' : numbers;
}

export const helperWithoutQuality = 'This version of the voice helper doesn’t measure call quality.';
export const noQualityYet = 'No numbers yet.';

const measured = ({ lossPercent, jitterMs, rttMs }: CallQuality) => lossPercent !== undefined || jitterMs !== undefined || rttMs !== undefined;

function metric(value: number | undefined, unit = '', decimals = 1): string {
  return value === undefined ? '—' : `${String(Number(value.toFixed(decimals)))}${unit}`;
}

function VoiceDiagnosticsReadout({ client, participants = [], sharing, watched, shown, desktop, helper }: Props) {
  const [stats, setStats] = useState<Diagnostics>();
  const phone = usePhone();
  const inSight = useInSight(shown);
  const [measuring, setMeasuring] = useState(inSight);
  if (measuring !== inSight) {
    setMeasuring(inSight);
    setStats(undefined);
  }
  useEffect(() => {
    if (client === undefined || !inSight) return;
    let stopped = false;
    const stop = startDiagnostics(() => client.diagnosticsSources(), (sample) => {
      if (!stopped) setStats(sample);
    });
    return () => {
      stopped = true;
      stop();
    };
  }, [client, inSight]);
  const sent = stats?.sent;
  const numbers = useHelperNumbers(helper, inSight);
  const calls = desktop ? (typeof numbers === 'string' ? undefined : numbers) : stats?.calls;
  // Answered, but with nothing about anyone listed: say so beside the dashes.
  const nothingYet = desktop && calls !== undefined && !participants.some(({ principal }) => {
    const quality = calls.get(principal);
    return quality !== undefined && measured(quality);
  });
  return (
    <>
      <section aria-label="Call quality">
        <h3>Call quality</h3>
        {desktop && numbers === 'unsupported' ? <p className="hint">{helperWithoutQuality}</p> : participants.length === 0 ? (
          <p className="hint">No remote participants.</p>
        ) : (
          <ul>
            {participants.map(({ principal, name }) => {
              const quality = calls?.get(principal);
              return (
                <li key={principal}>
                  {name} · Packet loss {metric(quality?.lossPercent, '%')} · Jitter {metric(quality?.jitterMs, ' ms')} · Server RTT {metric(quality?.rttMs, ' ms')}
                </li>
              );
            })}
          </ul>
        )}
        {nothingYet && participants.length > 0 ? <p className="hint">{noQualityYet}</p> : null}
      </section>
      {sharing || watched.length > 0 ? (
        <section aria-label="Screen-share quality">
          <h3>Screen-share quality</h3>
          <ul>
            {sharing ? (
              <li>
                Your share · Capture {metric(sent?.captureFps, ' fps')} · Sent {metric(sent?.sentFps, ' fps')} · Resolution {sent?.size ?? '—'} · Limit {sent?.limitation ?? '—'} · Codec {sent?.codec ?? '—'}
              </li>
            ) : null}
            {watched.map(({ principal, name }) => {
              const share = stats?.received.get(principal);
              return (
                <li key={principal}>
                  {name} · Received {metric(share?.receivedFps, ' fps')} · Rendered {metric(share?.renderedFps, ' fps')} · Playback freezes {metric(share?.freezes, '', 0)} · Resolution {share?.size ?? '—'}
                  {phone && !desktop ? <> · Bitrate {metric(share?.bitrateMbps, ' Mbps')} · Packet loss {metric(share?.lossPercent, '%')}</> : null}
                </li>
              );
            })}
          </ul>
        </section>
      ) : null}
    </>
  );
}

export function VoiceDiagnostics(props: Props): ReactNode {
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <>
      <button type="button" className="more" aria-expanded={open} aria-controls={id} onClick={() => { setOpen(!open); }}>
        Voice diagnostics
      </button>
      <section id={id} className="voice-diagnostics" aria-label="Voice diagnostics" hidden={!open}>
        {open ? <VoiceDiagnosticsReadout {...props} /> : null}
      </section>
    </>
  );
}
