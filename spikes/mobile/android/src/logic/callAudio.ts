// The phone's call audio (the call mode and its routing), shared by the voice
// connections (#3711). There is one for the whole phone, and connections can
// overlap: a new one starts while the last is still closing. So it is stopped
// when the last connection that uses it lets go, and a connection that let go
// while the audio was starting leaves it stopped.
//
// The call mode follows each start and stop (#3743), and never comes before one:
// the SDK saves the phone's mode as it starts, and puts that back as it stops.
//
// Input: how to start and stop it, and which connection asks. Output: whether
// that connection still wants to go on.
export interface AudioSwitch {
  start(): Promise<void>;
  stop(): Promise<void>;
  // Asks for the phone's call mode, or gives it back.
  setMode(call: boolean): void;
}

export class CallAudio {
  private readonly users = new Set<object>();

  constructor(private readonly audio: AudioSwitch) {}

  // start resolves with false when the connection let go meanwhile.
  async start(user: object): Promise<boolean> {
    this.users.add(user);
    await this.audio.start();
    this.audio.setMode(true);
    if (this.users.has(user)) return true;
    // Its stop came before this start was done, and may have done nothing.
    if (this.users.size === 0) await this.stop();
    return false;
  }

  async letGo(user: object): Promise<void> {
    this.users.delete(user);
    if (this.users.size === 0) await this.stop();
  }

  // A new connection may have begun during the stop. The mode is asked for again
  // then, since the SDK's stop put the old one back. That can come before the SDK
  // has started for the new connection, and so save the call mode as the phone's.
  // It does no harm: the SDK's audio is stopped only here, and the mode always
  // follows.
  private async stop(): Promise<void> {
    try {
      await this.audio.stop();
    } finally {
      this.audio.setMode(this.users.size > 0);
    }
  }
}
