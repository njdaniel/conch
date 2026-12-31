// Voice options of the desktop strip (issue #1379, D3-8 of #771), driven by a
// fake native voice: no helper, no bridge, no network.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { useRef, type ComponentProps } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { NativeVoiceDevicesResult, NativeVoiceHelper, NativeVoiceView, VoiceCommandResult, VoiceSaveResult } from '../../platform/desktop/bridge';
import { DesktopOS } from '../../platform/os';
import type { NativeVoice } from '../../platform/types';
import type { VoiceControlPTT, VoiceControlPTTProblem, VoiceDevice } from '../../schema/generated';
import { helperWithoutQuality, VoiceDiagnostics } from '../VoiceDiagnostics';
import { pttProblemWords, pttWords, talkKeyNotSetUp } from './words';
import { micMissing, nextTime, noPipeWire, openMeans, speakersMissing, VoiceOptions } from './VoiceOptions';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const idle: NativeVoiceView = { status: 'idle', generation: 0, channel: null, retryable: false };
const helper = (over: Partial<NativeVoiceHelper> = {}): NativeVoiceHelper => ({ version: 2, phase: 'connected', capture: 'on', playback: 'on', transmitting: false, muted: false, deafened: false, blocked: [], talkMode: 'push_to_talk', ptt: 'ready', ...over });
const running = (over: Partial<NativeVoiceHelper> = {}): NativeVoiceView => ({ status: 'running', generation: 1, channel: 'general', retryable: false, helper: helper(over) });

const dev = (name: string, description: string, def = false): VoiceDevice => ({ name, description, default: def });
const mics = [dev('alsa_input.usb', 'USB Mic', true), dev('alsa_input.pci', 'Built-in Mic')];
const outs = [dev('alsa_output.pci', 'Speakers', true), dev('alsa_output.usb', 'Headset')];
const listed: NativeVoiceDevicesResult = { ok: true, pipewire: 'ok', synced: true, microphones: mics, speakers: outs };

class Fake {
  readonly calls: string[] = [];
  deviceAck: ((r: VoiceCommandResult) => void) | null = null;
  list: NativeVoiceDevicesResult = listed;
  saved: VoiceSaveResult = { ok: true };
  readonly nv: NativeVoice = {
    snapshot: () => idle,
    subscribe: () => () => undefined,
    join: () => Promise.reject(new Error('no')),
    leave: () => Promise.reject(new Error('no')),
    retry: () => Promise.reject(new Error('no')),
    setMute: () => Promise.resolve({ ok: true }),
    setDeafen: () => Promise.resolve({ ok: true }),
    setDevices: (d) => {
      this.calls.push(`setDevices ${JSON.stringify(d)}`);
      return new Promise((resolve) => {
        this.deviceAck = resolve;
      });
    },
    setTalkMode: (mode, save) => {
      this.calls.push(`setTalkMode ${mode} ${save === true ? 'and save' : 'live only'}`);
      return Promise.resolve({ ok: true, saved: save === true ? this.saved : undefined });
    },
    devices: () => Promise.resolve(this.list),
    saveDevice: (r) => {
      this.calls.push(`save ${r.key}=${r.value}`);
      return Promise.resolve(this.saved);
    },
  };
}

function OptionsUnderTest(props: Omit<ComponentProps<typeof VoiceOptions>, 'panel'>) {
  const panel = useRef<HTMLDivElement>(null);
  return <div ref={panel} tabIndex={-1}><VoiceOptions {...props} panel={panel} /></div>;
}

async function open(fake: Fake, view: NativeVoiceView = idle) {
  const r = render(<OptionsUnderTest source={fake.nv} view={view} open />);
  await waitFor(() => { expect(screen.queryByText('Listing devices…')).toBeNull(); });
  return r;
}

const mic = () => screen.getByLabelText<HTMLSelectElement>('Microphone');
const speakers = () => screen.getByLabelText<HTMLSelectElement>('Speakers');
const texts = (s: HTMLSelectElement) => Array.from(s.options).map((o) => o.text.replace(/[\u2068\u2069]/gu, ''));

describe('VoiceOptions saved choices', () => {
  it('preselects the saved microphone and speakers on first open', async () => {
    const fake = new Fake();
    fake.list = { ...listed, configuredInput: 'alsa_input.pci', configuredOutput: 'alsa_output.usb' };
    await open(fake);
    expect(mic().value).toBe('alsa_input.pci');
    expect(speakers().value).toBe('alsa_output.usb');
    expect(screen.getAllByText(/Chosen:/u).map((e) => e.textContent)).toEqual(['Chosen: Built-in Mic', 'Chosen: Headset']);
    expect(fake.calls).toEqual([]);
  });

  it('shows a saved device that is no longer listed as not found, with no alternative picked', async () => {
    const fake = new Fake();
    fake.list = { ...listed, configuredInput: 'alsa_input.gone' };
    await open(fake);
    expect(mic().value).toBe('alsa_input.gone');
    expect(texts(mic())[0]).toBe('alsa_input.gone (not found)');
    expect(screen.getByText(micMissing)).toBeTruthy();
    expect(speakers().value).toBe('');
  });

  it('keeps a choice made here over the saved one', async () => {
    const fake = new Fake();
    fake.list = { ...listed, configuredInput: 'alsa_input.pci' };
    await open(fake);
    fireEvent.change(mic(), { target: { value: 'alsa_input.usb' } });
    await waitFor(() => { expect(mic().value).toBe('alsa_input.usb'); });
  });
});

describe('VoiceOptions devices', () => {
  it('lists System default, then the microphones and speakers, marking the defaults', async () => {
    await open(new Fake());
    expect(texts(mic())).toEqual(['Choose microphone', 'System default', 'USB Mic (default)', 'Built-in Mic']);
    expect(texts(speakers())).toEqual(['Choose speakers', 'System default', 'Speakers (default)', 'Headset']);
  });

  it('says PipeWire is not available instead of listing', async () => {
    const fake = new Fake();
    fake.list = { ok: true, pipewire: 'unavailable', synced: true, microphones: [], speakers: [] };
    await open(fake);
    expect(screen.getByText(noPipeWire)).toBeTruthy();
    expect(screen.queryByLabelText('Microphone')).toBeNull();
  });

  it('describes an unavailable Windows device list without naming PipeWire', async () => {
    const fake = new Fake();
    fake.list = { ok: true, pipewire: 'unavailable', synced: true, microphones: [], speakers: [] };
    render(<DesktopOS.Provider value="win32"><OptionsUnderTest source={fake.nv} view={idle} open /></DesktopOS.Provider>);
    expect(await screen.findByText('Audio devices could not be listed on Windows.')).toBeTruthy();
    expect(screen.queryByText(noPipeWire)).toBeNull();
  });

  it('says why the list failed and offers a retry', async () => {
    const fake = new Fake();
    fake.list = { ok: false, error: 'timed-out' };
    await open(fake);
    expect(screen.getByText(/Devices could not be listed: The voice helper did not answer in time/u)).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Try again' })).toBeTruthy();
  });

  it('while not joined only saves, with the name or default', async () => {
    const fake = new Fake();
    await open(fake);
    fireEvent.change(mic(), { target: { value: 'alsa_input.pci' } });
    await waitFor(() => { expect(mic().value).toBe('alsa_input.pci'); });
    fireEvent.change(speakers(), { target: { value: 'default' } });
    await waitFor(() => { expect(speakers().value).toBe('default'); });
    expect(fake.calls).toEqual(['save audio.input=alsa_input.pci', 'save audio.output=default']);
  });

  // Every version from v2 on switches in the call (issue #3619).
  it.each([2, 3, 4, 5] as const)('while joined with helper v%s shows switching until the ack, applies, then saves and shows the confirmed capture', async (version) => {
    const fake = new Fake();
    const view = running({ version });
    const r = await open(fake, view);
    fireEvent.change(mic(), { target: { value: 'alsa_input.pci' } });
    expect(await screen.findByText('switching…')).toBeTruthy();
    expect(fake.calls).toEqual(['setDevices {"input":"alsa_input.pci"}']);
    await act(async () => {
      fake.deviceAck?.({ ok: true });
      await Promise.resolve();
    });
    await waitFor(() => { expect(fake.calls).toContain('save audio.input=alsa_input.pci'); });
    expect(screen.queryByText('switching…')).toBeNull();
    r.rerender(<OptionsUnderTest source={fake.nv} view={running({ version, capture: 'on' })} open />);
    expect(screen.getByText('Microphone is on')).toBeTruthy();
    expect(screen.getByText('Speakers are on')).toBeTruthy();
    expect(screen.queryByText(new RegExp(nextTime, 'u'))).toBeNull();
    fake.deviceAck = null;
    fireEvent.change(speakers(), { target: { value: 'alsa_output.usb' } });
    expect(fake.calls.at(-1)).toBe('setDevices {"output":"alsa_output.usb"}');
    await act(async () => {
      fake.deviceAck?.({ ok: true });
      await Promise.resolve();
    });
    await waitFor(() => { expect(fake.calls.at(-1)).toBe('save audio.output=alsa_output.usb'); });
  });

  // The helper is run for one save at a time: a second choice made during the
  // first would be heard now and not kept.
  it('takes one choice at a time, and the next once the first is kept', async () => {
    const fake = new Fake();
    await open(fake, running({ version: 5 }));
    fireEvent.change(mic(), { target: { value: 'alsa_input.pci' } });
    await waitFor(() => { expect(mic().disabled).toBe(true); });
    expect(speakers().disabled).toBe(true);
    expect(screen.getAllByText('switching…')).toHaveLength(1);
    await act(async () => {
      fake.deviceAck?.({ ok: true });
      await Promise.resolve();
    });
    await waitFor(() => { expect(speakers().disabled).toBe(false); });
    expect(mic().disabled).toBe(false);
    expect(fake.calls).toEqual(['setDevices {"input":"alsa_input.pci"}', 'save audio.input=alsa_input.pci']);
  });

  it.each([2, 5] as const)('does not save or show a choice that helper v%s refused', async (version) => {
    const fake = new Fake();
    await open(fake, running({ version }));
    const inUse = speakers().value;
    expect(inUse).not.toBe('alsa_output.usb');
    fireEvent.change(speakers(), { target: { value: 'alsa_output.usb' } });
    await waitFor(() => { expect(fake.deviceAck).not.toBeNull(); });
    await act(async () => {
      fake.deviceAck?.({ ok: false, error: 'busy' });
      await Promise.resolve();
    });
    expect(await screen.findByText('Voice could not switch; try again.')).toBeTruthy();
    expect(fake.calls.filter((c) => c.startsWith('save'))).toEqual([]);
    expect(speakers().value).toBe(inUse);
  });

  it.each([2, 5] as const)('a microphone missing after the switch is shown as missing with helper v%s, with no alternative', async (version) => {
    const fake = new Fake();
    await open(fake, running({ version, capture: 'unavailable', blocked: ['no_microphone'] }));
    expect(screen.getByText(micMissing)).toBeTruthy();
    expect(screen.queryByText(speakersMissing)).toBeNull();
    // Nothing was chosen on the person's behalf.
    expect(fake.calls).toEqual([]);
  });

  it('a chosen device the list lacks is shown as not found and not replaced', async () => {
    const fake = new Fake();
    fake.list = { ok: true, pipewire: 'ok', synced: true, microphones: [mics[0] as VoiceDevice], speakers: outs };
    await open(fake);
    // Choose it while listed, then it leaves the list on refresh.
    fireEvent.change(mic(), { target: { value: 'alsa_input.usb' } });
    await waitFor(() => { expect(mic().value).toBe('alsa_input.usb'); });
    fake.list = { ok: true, pipewire: 'ok', synced: true, microphones: [mics[1] as VoiceDevice], speakers: outs };
    fireEvent.click(screen.getByRole('button', { name: 'Refresh the list' }));
    await waitFor(() => { expect(texts(mic())).toContain('alsa_input.usb (not found)'); });
    expect(mic().value).toBe('alsa_input.usb');
    expect(screen.getByText(micMissing)).toBeTruthy();
  });

  it('a v1 helper takes the choices next time and only saves', async () => {
    const fake = new Fake();
    await open(fake, running({ version: 1, playback: undefined, talkMode: undefined }));
    expect(screen.getAllByText(new RegExp(nextTime, 'u')).length).toBeGreaterThan(0);
    fireEvent.change(mic(), { target: { value: 'alsa_input.pci' } });
    await waitFor(() => { expect(fake.calls).toEqual(['save audio.input=alsa_input.pci']); });
  });

  it('isolates a name carrying bidi format characters', async () => {
    const rlo = String.fromCharCode(0x202e);
    const fake = new Fake();
    fake.list = { ok: true, pipewire: 'ok', synced: true, microphones: [dev('evil', `Mic ${rlo}gnp.exe`)], speakers: [dev('s', 'Speakers')] };
    await open(fake);
    const option = Array.from(mic().options).find((o) => o.value === 'evil');
    expect(option?.text.includes(rlo)).toBe(false);
    expect(option?.text.startsWith(String.fromCharCode(0x2068))).toBe(true);
    expect(option?.text.endsWith(String.fromCharCode(0x2069))).toBe(true);
    fireEvent.change(mic(), { target: { value: 'evil' } });
    const chosen = await screen.findByText(/Chosen:/u);
    const bdi = chosen.querySelector('bdi');
    expect(bdi?.textContent).toBe('Mic gnp.exe');
    expect(chosen.textContent.includes(rlo)).toBe(false);
  });
});

describe('VoiceOptions moved sections', () => {
  it('renders Talk key, diagnostics and About talking after the existing settings', async () => {
    const fake = new Fake();
    const onKeySetup = vi.fn();
    const draw = (view: NativeVoiceView, binding?: string) => (
      <OptionsUnderTest
        source={fake.nv}
        view={view}
        open
        onKeySetup={onKeySetup}
        binding={binding}
        diagnostics={<VoiceDiagnostics desktop client={undefined} sharing={false} watched={[]} />}
      />
    );
    const ui = render(draw(running(), 'F9'));
    await waitFor(() => { expect(screen.queryByText('Listing devices…')).toBeNull(); });
    expect(screen.getByText('Talk key: F9.')).toBeTruthy();
    expect(screen.getByText('Talk key ready.')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Change talk key' }));
    expect(onKeySetup).toHaveBeenCalledWith('talk');

    fireEvent.click(screen.getByRole('button', { name: 'Voice diagnostics' }));
    expect(within(screen.getByRole('region', { name: 'Call quality' })).getByText(helperWithoutQuality)).toBeTruthy();
    expect(screen.getByRole('region', { name: 'About talking' })).toBeTruthy();
    const mode = screen.getByRole('group', { name: 'Talk mode' });
    const talk = screen.getByRole('region', { name: 'Talk key' });
    const diagnostics = document.querySelector('#voice-diagnostics-options');
    if (diagnostics === null) throw new Error('no diagnostics section');
    const about = screen.getByRole('region', { name: 'About talking' });
    expect(mode.compareDocumentPosition(talk)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(talk.compareDocumentPosition(diagnostics)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(diagnostics.compareDocumentPosition(about)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);

    ui.rerender(draw(running({ ptt: 'not_configured' })));
    expect(screen.getByText('No talk key chosen.')).toBeTruthy();
    expect(screen.getAllByText(talkKeyNotSetUp.text).length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole('button', { name: talkKeyNotSetUp.label }));
    expect(onKeySetup).toHaveBeenCalledTimes(2);
  });
});

describe('VoiceOptions talk mode', () => {
  it('shows the helper confirmed mode and changes to push to talk at once', async () => {
    const fake = new Fake();
    await open(fake, running({ talkMode: 'open' }));
    const ptt = screen.getByRole<HTMLInputElement>('radio', { name: 'Push to talk' });
    expect(screen.getByRole<HTMLInputElement>('radio', { name: 'Open microphone' }).checked).toBe(true);
    fireEvent.click(ptt);
    await waitFor(() => { expect(fake.calls).toEqual(['setTalkMode push_to_talk and save']); });
  });

  it.each([2, 3] as const)('confirms, switches and saves open microphone in one request with helper v%s', async (version) => {
    vi.spyOn(HTMLElement.prototype, 'offsetParent', 'get').mockReturnValue(document.body);
    const fake = new Fake();
    const { rerender } = await open(fake, running({ version }));
    const openMic = screen.getByRole<HTMLInputElement>('radio', { name: 'Open microphone' });
    fireEvent.click(openMic);
    const box = screen.getByRole('alertdialog');
    expect(within(box).getByText(new RegExp(openMeans, 'u'))).toBeTruthy();
    expect(fake.calls).toEqual([]);
    const cancel = within(box).getByRole('button', { name: 'Cancel' });
    cancel.focus();
    fireEvent.click(cancel);
    expect(fake.calls).toEqual([]);
    expect(screen.queryByRole('alertdialog')).toBeNull();
    expect(document.activeElement).toBe(openMic);
    fireEvent.click(openMic);
    fireEvent.click(screen.getByRole('button', { name: 'Use open microphone' }));
    expect(screen.queryByRole('alertdialog')).toBeNull();
    expect(openMic.matches(':disabled')).toBe(true);
    expect(document.activeElement).toBe(mic());
    await waitFor(() => { expect(fake.calls).toEqual(['setTalkMode open and save']); });
    await waitFor(() => { expect(screen.queryByText('switching…')).toBeNull(); });
    rerender(<OptionsUnderTest source={fake.nv} view={running({ version, talkMode: 'open' })} open />);
    expect(openMic.checked).toBe(true);
    expect(document.activeElement).toBe(mic());
    expect(screen.queryByText('Could not keep that choice for next time.')).toBeNull();
  });

  it('focuses the panel when the open-microphone switch fails and no control is enabled', async () => {
    vi.spyOn(HTMLElement.prototype, 'offsetParent', 'get').mockReturnValue(document.body);
    const fake = new Fake();
    fake.list = { ok: true, pipewire: 'unavailable', synced: true, microphones: [], speakers: [] };
    vi.spyOn(fake.nv, 'setTalkMode').mockResolvedValue({ ok: false, error: 'busy' });
    const { container } = await open(fake, running());
    fireEvent.click(screen.getByRole('radio', { name: 'Open microphone' }));
    fireEvent.click(screen.getByRole('button', { name: 'Use open microphone' }));
    expect(screen.queryByRole('alertdialog')).toBeNull();
    expect(document.activeElement).toBe(container.firstElementChild);
    expect(await screen.findByText('Voice could not switch; try again.')).toBeTruthy();
    expect(screen.getByRole('radio', { name: 'Push to talk', checked: true })).toBeTruthy();
    expect(document.activeElement).toBe(container.firstElementChild);
  });

  it('reports a save failure separately from the live switch', async () => {
    const fake = new Fake();
    fake.saved = { ok: false, error: 'failed' };
    await open(fake, running());
    fireEvent.click(screen.getByRole('radio', { name: 'Open microphone' }));
    fireEvent.click(screen.getByRole('button', { name: 'Use open microphone' }));
    expect(await screen.findByText('Could not keep that choice for next time.')).toBeTruthy();
    expect(fake.calls).toEqual(['setTalkMode open and save']);
  });

  it('while not joined only saves the mode', async () => {
    const fake = new Fake();
    await open(fake);
    fireEvent.click(screen.getByRole('radio', { name: 'Push to talk' }));
    await waitFor(() => { expect(fake.calls).toEqual(['save audio.talk_mode=push_to_talk']); });
  });

  it('no talk-key problem state changes the talk mode', async () => {
    const ptts = Object.keys(pttWords) as VoiceControlPTT[];
    const problems = Object.keys(pttProblemWords) as VoiceControlPTTProblem[];
    expect(ptts.length).toBeGreaterThan(0);
    expect(problems.length).toBeGreaterThan(0);
    const fake = new Fake();
    for (const ptt of ptts) {
      for (const problem of [undefined, ...problems]) {
        const { unmount } = render(<OptionsUnderTest source={fake.nv} view={running({ ptt, pttProblem: problem, blocked: ['key_device_lost'] })} open />);
        await waitFor(() => { expect(screen.queryByText('Listing devices…')).toBeNull(); });
        unmount();
      }
    }
    expect(fake.calls).toEqual([]);
  });
});
