// The phone's call audio (the call mode and its routing), shared by the voice
// connections (#3711). There is one for the whole phone, and connections can
// overlap: a new one starts while the last is still closing. So it is stopped
// when the last connection that uses it lets go, and a connection that let go
// while the audio was starting leaves it stopped.
//
// Input: how to start and stop it, and which connection asks. Output: whether
// that connection still wants to go on.
export interface AudioSwitch {
  start(): Promise<void>;
  stop(): Promise<void>;
}

export class CallAudio {
  private readonly users = new Set<object>();

  constructor(private readonly audio: AudioSwitch) {}

  // start resolves with false when the connection let go meanwhile.
  async start(user: object): Promise<boolean> {
    this.users.add(user);
    await this.audio.start();
    if (this.users.has(user)) return true;
    // Its stop came before this start was done, and may have done nothing.
    if (this.users.size === 0) await this.audio.stop();
    return false;
  }

  async letGo(user: object): Promise<void> {
    this.users.delete(user);
    if (this.users.size === 0) await this.audio.stop();
  }
}
