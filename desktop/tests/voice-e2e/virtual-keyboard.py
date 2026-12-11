"""A virtual keyboard for the Linux push-to-talk test (issue #2638), through uinput.

Usage: virtual-keyboard.py NAME CODE...

It creates a kernel input device called NAME that can send only the evdev key
codes given (97 is KEY_RIGHTCTRL, 119 is KEY_PAUSE), and prints one JSON line
when it is there:

    {"ready": true, "node": "/dev/input/event7"}

The device is a real event device: a reader opens and reads it exactly as it
reads a USB keyboard. Then it reads commands on standard input, one per line,
and answers each with one JSON line:

    down CODE   press the key          {"down": CODE, "at": <ms since the epoch>}
    up CODE     release it             {"up": CODE, "at": <ms>}
    replug      remove the device and create it again, as unplugging a
                keyboard and plugging it back in does; the new node has none
                of the old one's permissions    {"ready": true, "node": ...}

"at" is taken just after the event and its report were written, on the same
clock as Date.now() in the test. End of input, or SIGTERM, removes the device.

It needs write access to /dev/uinput, and nothing else: no root. Only the
Python standard library (fcntl.ioctl and struct), so the test adds no
package. The key codes are the test's own; nothing here reads a keyboard.
"""

import fcntl
import json
import os
import signal
import struct
import sys
import time

# linux/uinput.h: _IOW('U', 100, int), _IOW('U', 101, int),
# _IOW('U', 3, struct uinput_setup) with sizeof 92, _IO('U', 1), _IO('U', 2).
UI_SET_EVBIT = 0x40045564
UI_SET_KEYBIT = 0x40045565
UI_DEV_SETUP = 0x405C5503
UI_DEV_CREATE = 0x5501
UI_DEV_DESTROY = 0x5502
SYSNAME_LEN = 64
# _IOC(_IOC_READ, 'U', 44, len): UI_GET_SYSNAME(len).
UI_GET_SYSNAME = (2 << 30) | (SYSNAME_LEN << 16) | (ord("U") << 8) | 44

EV_SYN = 0
EV_KEY = 1
SYN_REPORT = 0
BUS_VIRTUAL = 0x06
# struct input_event: struct timeval (two longs), __u16 type, __u16 code, __s32 value.
EVENT = struct.Struct("@llHHi")
# struct uinput_setup: struct input_id (four __u16), char name[80], __u32 ff_effects_max.
SETUP = struct.Struct("@HHHH80sI")


def say(**fields):
    sys.stdout.write(json.dumps(fields) + "\n")
    sys.stdout.flush()


class Keyboard:
    def __init__(self, name, codes):
        self.name = name.encode()
        self.codes = codes
        self.fd = None

    def create(self):
        fd = os.open("/dev/uinput", os.O_WRONLY | os.O_NONBLOCK | os.O_CLOEXEC)
        try:
            fcntl.ioctl(fd, UI_SET_EVBIT, EV_KEY)
            for code in self.codes:
                fcntl.ioctl(fd, UI_SET_KEYBIT, code)
            fcntl.ioctl(fd, UI_DEV_SETUP, SETUP.pack(BUS_VIRTUAL, 0x1209, 0x2638, 1, self.name, 0))
            fcntl.ioctl(fd, UI_DEV_CREATE)
            sysname = fcntl.ioctl(fd, UI_GET_SYSNAME, bytes(SYSNAME_LEN)).split(b"\0", 1)[0].decode()
        except BaseException:
            os.close(fd)
            raise
        self.fd = fd
        # The kernel adds the event node under the input device a moment later.
        base = os.path.join("/sys/devices/virtual/input", sysname)
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            events = [e for e in os.listdir(base) if e.startswith("event")] if os.path.isdir(base) else []
            if events:
                return "/dev/input/" + events[0]
            time.sleep(0.02)
        raise RuntimeError("the kernel made no event node for the virtual keyboard")

    def destroy(self):
        if self.fd is None:
            return
        fd, self.fd = self.fd, None
        try:
            fcntl.ioctl(fd, UI_DEV_DESTROY)
        finally:
            os.close(fd)

    def key(self, code, value):
        if self.fd is None or code not in self.codes:
            raise ValueError("not a key of this keyboard")
        os.write(self.fd, EVENT.pack(0, 0, EV_KEY, code, value) + EVENT.pack(0, 0, EV_SYN, SYN_REPORT, 0))


def main():
    if len(sys.argv) < 3:
        sys.stderr.write(__doc__)
        return 2
    keyboard = Keyboard(sys.argv[1], [int(code) for code in sys.argv[2:]])
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
    try:
        say(ready=True, node=keyboard.create())
        for line in sys.stdin:
            words = line.split()
            if words == ["replug"]:
                keyboard.destroy()
                say(ready=True, node=keyboard.create())
            elif len(words) == 2 and words[0] in ("down", "up"):
                code = int(words[1])
                keyboard.key(code, 1 if words[0] == "down" else 0)
                say(**{words[0]: code, "at": time.time_ns() // 1_000_000})
            else:
                raise ValueError("unknown command")
    finally:
        keyboard.destroy()
    return 0


if __name__ == "__main__":
    sys.exit(main())
