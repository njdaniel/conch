"""Ask the app's window to close, as a window manager's close button does.

Usage: close-window.py PID [viewable]. It sends WM_DELETE_WINDOW (ICCCM) to each viewable
top-level window of that process on $DISPLAY. Chromium turns that into the
window's own close request, so Electron's BrowserWindow 'close' event runs, and
with it close-to-tray. A CDP Page.close or window.close() would destroy the
page instead. Prints how many windows were asked. With "viewable" it asks
nothing and prints how many of the process's top-level windows are mapped (a
window hidden to the tray is not; Chromium's visibilityState does not follow
that without a window manager). It needs xwininfo for that. It uses libX11 through
ctypes, so the smoke test needs no extra package.
"""

import ctypes as c
import subprocess
import sys

x11 = c.CDLL("libX11.so.6")
ptr, ulong = c.c_void_p, c.c_ulong

x11.XOpenDisplay.restype = ptr
x11.XOpenDisplay.argtypes = [c.c_char_p]
x11.XDefaultRootWindow.restype = ulong
x11.XDefaultRootWindow.argtypes = [ptr]
x11.XInternAtom.restype = ulong
x11.XInternAtom.argtypes = [ptr, c.c_char_p, c.c_int]
x11.XQueryTree.argtypes = [ptr, ulong, c.POINTER(ulong), c.POINTER(ulong), c.POINTER(c.POINTER(ulong)), c.POINTER(c.c_uint)]
x11.XGetWindowProperty.argtypes = [ptr, ulong, ulong, c.c_long, c.c_long, c.c_int, ulong, c.POINTER(ulong), c.POINTER(c.c_int), c.POINTER(ulong), c.POINTER(ulong), c.POINTER(c.POINTER(c.c_ubyte))]
x11.XSendEvent.argtypes = [ptr, ulong, c.c_int, c.c_long, ptr]
x11.XFlush.argtypes = [ptr]
x11.XFree.argtypes = [ptr]


class ClientMessage(c.Structure):
    _fields_ = [
        ("type", c.c_int), ("serial", ulong), ("send_event", c.c_int), ("display", ptr), ("window", ulong),
        ("message_type", ulong), ("format", c.c_int), ("data", c.c_long * 5),
    ]


class Event(c.Union):
    _fields_ = [("message", ClientMessage), ("pad", c.c_long * 24)]


display = x11.XOpenDisplay(None)
if not display:
    raise SystemExit("no X display")
pid = int(sys.argv[1])
pid_atom = x11.XInternAtom(display, b"_NET_WM_PID", 1)
protocols = x11.XInternAtom(display, b"WM_PROTOCOLS", 0)
delete = x11.XInternAtom(display, b"WM_DELETE_WINDOW", 0)


def owner(window):
    kind, fmt, count, rest = ulong(), c.c_int(), ulong(), ulong()
    data = c.POINTER(c.c_ubyte)()
    x11.XGetWindowProperty(display, window, pid_atom, 0, 1, 0, 0, c.byref(kind), c.byref(fmt), c.byref(count), c.byref(rest), c.byref(data))
    if not data:
        return None
    value = c.cast(data, c.POINTER(c.c_ulong))[0] if fmt.value == 32 else None
    x11.XFree(data)
    return value


def walk(window):
    root, parent, kids, count = ulong(), ulong(), c.POINTER(ulong)(), c.c_uint()
    if not x11.XQueryTree(display, window, c.byref(root), c.byref(parent), c.byref(kids), c.byref(count)):
        return
    found = [kids[i] for i in range(count.value)]
    if kids:
        x11.XFree(kids)
    for child in found:
        yield child
        yield from walk(child)


def viewable(window):
    info = subprocess.run(["xwininfo", "-id", str(window)], capture_output=True, text=True, check=False).stdout
    return "Map State: IsViewable" in info


asked = 0
for window in walk(x11.XDefaultRootWindow(display)):
    if owner(window) != pid:
        continue
    if len(sys.argv) > 2:
        asked += 1 if viewable(window) else 0
        continue
    event = Event()
    event.message.type = 33  # ClientMessage
    event.message.window = window
    event.message.message_type = protocols
    event.message.format = 32
    event.message.data[0] = delete
    event.message.data[1] = 0  # CurrentTime
    x11.XSendEvent(display, window, 0, 0, c.byref(event))
    asked += 1
x11.XFlush(display)
print(asked)
