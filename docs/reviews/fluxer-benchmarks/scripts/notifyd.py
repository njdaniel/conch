#!/usr/bin/env python3
"""A minimal org.freedesktop.Notifications server for B9 (issue #3013).

Owns the notification service on the private session bus it is started on (never
the user's own), and appends one JSON line per Notify call to the file named in
argv[1]: monotonic and UTC time, app name, summary and body. It shows nothing.
"""
import json
import sys
import time

import dbus
import dbus.service
from dbus.mainloop.glib import DBusGMainLoop
from gi.repository import GLib

LOG = sys.argv[1]


class Server(dbus.service.Object):
    def __init__(self, bus):
        self.next_id = 0
        name = dbus.service.BusName("org.freedesktop.Notifications", bus, do_not_queue=True)
        super().__init__(name, "/org/freedesktop/Notifications")

    @dbus.service.method("org.freedesktop.Notifications", in_signature="susssasa{sv}i", out_signature="u")
    def Notify(self, app_name, replaces_id, app_icon, summary, body, actions, hints, timeout):
        self.next_id += 1
        with open(LOG, "a") as f:
            f.write(json.dumps({"mono": time.monotonic(), "utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                                "id": self.next_id, "replaces": int(replaces_id), "app": str(app_name),
                                "summary": str(summary), "body": str(body)}) + "\n")
        return dbus.UInt32(self.next_id)

    @dbus.service.method("org.freedesktop.Notifications", in_signature="", out_signature="as")
    def GetCapabilities(self):
        return ["body", "actions"]

    @dbus.service.method("org.freedesktop.Notifications", in_signature="u", out_signature="")
    def CloseNotification(self, nid):
        pass

    @dbus.service.method("org.freedesktop.Notifications", in_signature="", out_signature="ssss")
    def GetServerInformation(self):
        return ("bench3013-notifyd", "bench3013", "1", "1.2")


DBusGMainLoop(set_as_default=True)
srv = Server(dbus.SessionBus())
print("notifyd ready", flush=True)
GLib.MainLoop().run()
