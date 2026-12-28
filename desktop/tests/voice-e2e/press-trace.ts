// Timings on the keyboard's wall clock. Sender frames are counted at the
// handoff to libwebrtc, and packets are counted separately at the receiver.
import type { FeedSample } from './mic-input.ts';
import { microphoneToneThreshold } from './mic-pacing.ts';
import type { WitnessSample } from './mic-recording.ts';

export interface TimeRange {
  readonly from: number;
  readonly to: number;
}

export interface CaptureSample {
  readonly at: number;
  readonly stream: number;
  readonly pushed: number;
  readonly dropped: number;
  readonly streaming: boolean;
}

export interface FrameSample {
  readonly at: number;
  readonly passedGate: boolean;
  readonly sentAt: number | null;
}

export interface GateSample {
  readonly at: number;
  readonly open: boolean;
}

export interface ReceiveSample {
  readonly at: number;
  readonly id: string;
  readonly packetsReceived: number;
  readonly packetsLost: number;
  readonly concealedSamples?: number;
  readonly silentConcealedSamples?: number;
  readonly jitterBufferEmittedCount?: number;
  readonly jitterBufferDelay?: number;
  readonly totalSamplesReceived?: number;
  readonly totalAudioEnergy?: number;
}

interface PipeWireReport {
  readonly at: number;
  readonly report: string;
}

export interface PressTrace {
  readonly feed: readonly FeedSample[];
  readonly pipeWire: readonly PipeWireReport[] | null;
  readonly witness: readonly WitnessSample[];
  readonly witnessTicks?: readonly { readonly at: number }[];
  readonly capture: readonly CaptureSample[];
  readonly gate: readonly GateSample[];
  readonly frames: readonly FrameSample[];
  readonly receive: readonly ReceiveSample[];
}

export function helperTrace(log: string, { from, to }: TimeRange): Pick<PressTrace, 'capture' | 'frames' | 'gate'> {
  const capture: CaptureSample[] = [];
  const frames: FrameSample[] = [];
  const gate: GateSample[] = [];
  for (const line of log.split('\n')) {
    const [kind, stamp, ...values] = line.trim().split(' ');
    const at = Number(stamp);
    if (!Number.isFinite(at) || at < from || at > to) continue;
    const [a, b, c, d] = values;
    switch (kind) {
      case 'capture':
        if (a !== undefined && b !== undefined && c !== undefined && (d === 'true' || d === 'false')) {
          capture.push({ at, stream: Number(a), pushed: Number(b), dropped: Number(c), streaming: d === 'true' });
        }
        break;
      case 'frame':
        if ((a === 'true' || a === 'false') && b !== undefined) {
          frames.push({ at, passedGate: a === 'true', sentAt: Number(b) || null });
        }
        break;
      case 'gate':
        if (a === 'open' || a === 'closed') gate.push({ at, open: a === 'open' });
        break;
    }
  }
  capture.sort((a, b) => a.at - b.at);
  return { capture, frames, gate };
}

// PipeWire prints local time without a date. Pick the day nearest the press.
export function pipeWireTrace(log: string, { from, to }: TimeRange): PipeWireReport[] {
  const result: PipeWireReport[] = [];
  for (const line of log.split('\n')) {
    const match = /\[(\d\d):(\d\d):(\d\d)\.(\d{3})\d*\].*mod\.pipe-tunnel.*capture_stream_process\(\)\]\s+(underrun|resync|out of buffers)\b/u.exec(line);
    if (match === null) continue;
    const [, hour, minute, second, ms, report] = match;
    const time = new Date(from);
    time.setHours(Number(hour), Number(minute), Number(second), Number(ms));
    if (time.getTime() - from > 43_200_000) time.setDate(time.getDate() - 1);
    if (from - time.getTime() > 43_200_000) time.setDate(time.getDate() + 1);
    const at = time.getTime();
    if (report !== undefined && at >= from && at <= to) result.push({ at, report });
  }
  return result;
}

function covering<T extends { readonly at: number }>(rows: readonly T[], { from, to }: TimeRange): T[] {
  const first = rows.findLastIndex(({ at }) => at <= from);
  const last = rows.findIndex(({ at }) => at >= to);
  return first >= 0 && last > first ? rows.slice(first, last + 1) : [];
}

// Only count a flat counter while the probe itself is still running. Require
// capture to resume on the same stream so that a disconnect isn't a source stall.
function captureStalls(rows: readonly CaptureSample[], limitMs: number): TimeRange[] {
  const stalls: TimeRange[] = [];
  let from: number | undefined;
  for (const [i, sample] of rows.entries()) {
    const prior = rows[i - 1];
    if (prior === undefined) continue;
    const comparable = sample.at - prior.at <= 25 && sample.stream === prior.stream &&
      sample.streaming && prior.streaming && sample.dropped === prior.dropped;
    if (comparable && sample.pushed === prior.pushed) {
      from ??= prior.at;
    } else {
      if (comparable && sample.pushed > prior.pushed && from !== undefined && prior.at - from > limitMs) {
        stalls.push({ from, to: prior.at });
      }
      from = undefined;
    }
  }
  return stalls;
}

function precedesDropout({ from, to }: TimeRange, observed: TimeRange, budgetMs: number): boolean {
  return observed.from >= from && observed.from - from <= budgetMs &&
    observed.to >= to && observed.to - to <= budgetMs;
}

function pipeWireStall(trace: PressTrace, observed: TimeRange, limitMs: number, budgetMs: number): TimeRange | undefined {
  // When the source wakes, its backlog can reach the helper in one batch.
  // Look back through a full path budget, since key-onset latency can be
  // shorter than the time buffered by the middle of the hold.
  const candidates = captureStalls(trace.capture, limitMs).filter((gap) =>
    precedesDropout(gap, observed, budgetMs) &&
    Math.abs((observed.to - observed.from) - (gap.to - gap.from)) <= limitMs);
  const gap = candidates.length === 1 ? candidates[0] : undefined;
  if (gap === undefined) return undefined;
  const sourceReport = trace.pipeWire?.some(({ at, report }) =>
    (report === 'out of buffers' || report === 'underrun') && at >= gap.from && at <= gap.to + 25) === true;
  if (!sourceReport) return undefined;

  const gate = trace.gate.findLast(({ at }) => at <= gap.from);
  const handoffBefore = trace.frames.some(({ sentAt }) =>
    sentAt !== null && sentAt >= gap.from - limitMs && sentAt <= gap.from + 20);
  const handoffAfter = trace.frames.some(({ sentAt }) =>
    sentAt !== null && sentAt >= gap.to - 10 && sentAt <= gap.to + limitMs);
  // A second handoff gap after capture resumed can be a separate drop.
  const sentAfter = trace.frames.flatMap(({ sentAt }) =>
    sentAt !== null && sentAt >= gap.to - 10 ? [sentAt] : []);
  const laterHandoffGap = sentAfter.some((at, i) => {
    const prior = sentAfter[i - 1];
    return prior !== undefined && prior < observed.to && at - prior > limitMs;
  });
  const matches = gate?.open === true && handoffBefore && handoffAfter &&
    !laterHandoffGap &&
    !trace.gate.some(({ at, open }) => !open && at >= gap.from && at < observed.to) &&
    !trace.frames.some(({ at, sentAt }) =>
      (at > gap.from + 20 && at < gap.to - 10) ||
      (sentAt !== null && sentAt > gap.from + 20 && sentAt < gap.to - 10));
  return matches ? gap : undefined;
}

function witnessSound(trace: PressTrace, gap: TimeRange, limitMs: number): 'heard' | 'lost' | 'unknown' {
  // The virtual source carries only the test tone. Allow one capture frame
  // around the edges for different graph and probe wake-up times.
  const loud = trace.witness.filter(({ level }) => level >= microphoneToneThreshold);
  if (loud.some(({ at }) => at > gap.from + 20 && at < gap.to - 10)) return 'heard';

  const before = loud.findLast(({ at }) => at <= gap.from + 20);
  const after = loud.find(({ at }) => at >= gap.to - 10);
  if (before === undefined || after === undefined || before.at < gap.from - 25 || after.at > gap.to + 25 ||
    after.at - before.at <= limitMs) return 'unknown';

  // A source pause can leave the recorder without PCM until it resumes.
  // Require tone on both sides and proof that the local reader kept running.
  const reader = covering(trace.witnessTicks ?? [], { from: before.at, to: after.at });
  return reader.length > 0 && reader.every(({ at }, i) => at - (reader[i - 1]?.at ?? at) <= 25) ? 'lost' : 'unknown';
}

function feederUnderran(trace: PressTrace, quietAt: number, limitMs: number): boolean {
  return trace.feed.some((tick, i) => {
    const before = trace.feed[i - 1];
    if (before === undefined || tick.at - before.at <= limitMs || quietAt < before.at || quietAt > tick.at + 25) return false;
    // A tick can be interrupted after it reads the clock. In that case the
    // following tick skips the late chunks.
    const skipped = trace.feed.some((s) => s.at >= tick.at && s.at <= tick.at + 25 && s.skippedChunks > 0);
    return skipped && trace.pipeWire?.some(({ at, report }) => report === 'underrun' && at >= before.at && at <= tick.at + 25) === true;
  });
}

// PipeWire may zero-fill after the FIFO runs out while the helper keeps
// capturing and sending. A retake needs the late feeder tick and sampled
// silence at the independent recorder, bracketed by the tone.
function feederStall(trace: PressTrace, observed: TimeRange, limitMs: number, budgetMs: number): boolean {
  let prior: WitnessSample | undefined;
  let silence: number | undefined;
  for (const sample of trace.witness) {
    if (prior === undefined || sample.at - prior.at > 25) silence = undefined;
    if (sample.level >= microphoneToneThreshold) {
      if (silence !== undefined && sample.at - silence > limitMs &&
        precedesDropout({ from: silence, to: sample.at }, observed, budgetMs) &&
        Math.abs((sample.at - silence) - (observed.to - observed.from)) <= limitMs &&
        feederUnderran(trace, silence, limitMs)) return true;
      silence = undefined;
    } else if (prior !== undefined && prior.level >= microphoneToneThreshold && sample.at - prior.at <= 25) {
      silence = sample.at;
    }
    prior = sample;
  }
  return false;
}

export function dropoutStage(trace: PressTrace | undefined, observed: TimeRange, onsetMs: number, limitMs: number, budgetMs: number): {
  readonly stage: string;
  readonly retry: boolean;
} {
  // The press onset estimates time in flight. Use the interior of that
  // interval for correlation, since the capture quantum and analyser window
  // blur both edges. This allowance never changes the 50 ms dropout limit.
  const upstream = { from: observed.from - onsetMs + 15, to: observed.to - onsetMs - 15 };
  const capture = covering(trace?.capture ?? [], upstream);
  const first = capture[0];
  const last = capture.at(-1);
  const covered = first !== undefined && last !== undefined && capture.every((s, i) =>
    s.stream === first.stream && s.at - (capture[i - 1]?.at ?? s.at) <= 25);
  const frames = trace?.frames.filter(({ at }) => at >= upstream.from && at <= upstream.to) ?? [];
  const noDelivery = covered && first.pushed === last.pushed && first.dropped === last.dropped;
  // Keep evidence of a sender fault ahead of any possible source stall.
  if (frames.length > 0 && frames.every(({ passedGate }) => !passedGate)) {
    return { stage: 'the helper gate was closed while capture delivered frames', retry: false };
  }
  if (covered && first.dropped !== last.dropped) {
    return { stage: 'the helper capture ring dropped samples', retry: false };
  }
  const probeStalled = trace?.capture.some(({ at }, i, rows) => {
    const prior = rows[i - 1];
    return prior !== undefined && at - prior.at > limitMs &&
      precedesDropout({ from: prior.at, to: at }, observed, budgetMs) &&
      !trace.frames.some(({ sentAt }) => sentAt !== null && sentAt > prior.at + 20 && sentAt < at - 10);
  }) === true;
  if (probeStalled) {
    return { stage: 'helper capture timing and track handoff stopped during the dropout', retry: false };
  }
  const sourceGap = trace === undefined ? undefined : pipeWireStall(trace, observed, limitMs, budgetMs);
  if (trace !== undefined && sourceGap !== undefined) {
    const witness = witnessSound(trace, sourceGap, limitMs);
    if (witness === 'lost') {
      return { stage: 'tone source into PipeWire stalled; the witness lost the tone while helper capture stopped', retry: true };
    }
    if (witness === 'heard') {
      return { stage: 'helper capture stopped delivering while the PipeWire witness still heard the tone', retry: false };
    }
    return { stage: 'helper capture stopped delivering; the PipeWire witness did not confirm a source stall', retry: false };
  }
  if (noDelivery || (covered && capture.every(({ streaming }) => !streaming))) {
    return { stage: 'helper capture stopped delivering; the source stall is unconfirmed', retry: false };
  }
  const sends = (trace?.frames ?? []).flatMap(({ sentAt }) => sentAt === null ? [] : [{ at: sentAt }]);
  const handoffs = covering(sends, upstream);
  const handoffStalled = handoffs.some((s, i) => s.at - (handoffs[i - 1]?.at ?? s.at) > limitMs);
  const sent = sends.some(({ at }) => at >= upstream.from && at <= upstream.to);
  if ((!sent || handoffStalled) && (covered || frames.length > 0)) {
    return { stage: 'track handoff stopped while helper capture delivered', retry: false };
  }

  if (trace !== undefined && covered && first.pushed < last.pushed && handoffs.length > 1 &&
    frames.every(({ passedGate }) => passedGate) && feederStall(trace, observed, limitMs, budgetMs)) {
    return { stage: 'the FIFO feeder stalled and the PipeWire witness heard silence while helper capture delivered frames', retry: true };
  }

  const feedUnderrun = trace?.pipeWire?.some(({ at, report }) =>
    report === 'underrun' && at <= observed.from && observed.from - at <= budgetMs &&
    trace.feed.some((sample) => sample.skippedChunks * 10 > limitMs &&
      at >= sample.at - sample.skippedChunks * 10 - limitMs && at <= sample.at + 25)) === true;
  if (feedUnderrun && covered && first.pushed < last.pushed) {
    return { stage: 'the tone source underrun coincided with the silence; helper capture still delivered frames', retry: false };
  }

  const reception = covering(trace?.receive ?? [], observed);
  const begin = reception[0];
  const end = reception.at(-1);
  if (sent && begin !== undefined && end !== undefined && reception.every(({ id }) => id === begin.id)) {
    if (begin.packetsReceived === end.packetsReceived && end.at - begin.at <= observed.to - observed.from + 60) {
      return { stage: 'listener RTP reception stopped after track handoff', retry: false };
    }
    if ((end.concealedSamples ?? 0) > (begin.concealedSamples ?? 0)) {
      return { stage: 'listener jitter buffer reported concealment after track handoff', retry: false };
    }
    return { stage: 'silence at the listener after track handoff; RTP packets arrived', retry: false };
  }
  return { stage: 'silence at the listener; where it started is unconfirmed', retry: false };
}
