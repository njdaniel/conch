"""A minimal freedesktop notification server on the smoke test's private bus.

Xvfb and the headless session have no notification server, and the
developer's own must never be reached (its notices would show on their
screen). This one owns org.freedesktop.Notifications on the private bus,
prints one JSON line per Notify call (id, summary, body) on stdout, and has
one method of its own, SmokeClick(u id), that clicks a notice the way a
server does: ActionInvoked(id, "default") and then NotificationClosed(id, 2).
It uses the GLib the isolated bus already needs, through Python's standard
library, as tray-watcher.py does.
"""

import ctypes as c
import json

gio = c.CDLL("libgio-2.0.so.0")
glib = c.CDLL("libglib-2.0.so.0")
ptr, string, uint = c.c_void_p, c.c_char_p, c.c_uint


def bind(lib, name, result, *params):
    function = getattr(lib, name)
    function.restype = result
    function.argtypes = params
    return function


bus_get = bind(gio, "g_bus_get_sync", ptr, c.c_int, ptr, ptr)
own_name = bind(gio, "g_bus_own_name_on_connection", uint, ptr, string, uint, ptr, ptr, ptr, ptr)
new_node = bind(gio, "g_dbus_node_info_new_for_xml", ptr, string, ptr)
interface = bind(gio, "g_dbus_node_info_lookup_interface", ptr, ptr, string)
register = bind(gio, "g_dbus_connection_register_object", uint, ptr, string, ptr, ptr, ptr, ptr, ptr)
reply = bind(gio, "g_dbus_method_invocation_return_value", None, ptr, ptr)
emit = bind(gio, "g_dbus_connection_emit_signal", c.c_int, ptr, string, string, string, string, ptr, ptr)
child = bind(glib, "g_variant_get_child_value", ptr, ptr, c.c_size_t)
get_string = bind(glib, "g_variant_get_string", string, ptr, ptr)
get_uint32 = bind(glib, "g_variant_get_uint32", c.c_uint32, ptr)
unref = bind(glib, "g_variant_unref", None, ptr)
new_string = bind(glib, "g_variant_new_string", ptr, string)
new_uint32 = bind(glib, "g_variant_new_uint32", ptr, c.c_uint32)
new_strv = bind(glib, "g_variant_new_strv", ptr, c.POINTER(string), c.c_ssize_t)
new_tuple = bind(glib, "g_variant_new_tuple", ptr, c.POINTER(ptr), c.c_size_t)
new_loop = bind(glib, "g_main_loop_new", ptr, ptr, c.c_int)
run = bind(glib, "g_main_loop_run", None, ptr)

NAME = b"org.freedesktop.Notifications"
PATH = b"/org/freedesktop/Notifications"
XML = b"""<node><interface name="org.freedesktop.Notifications">
  <method name="GetCapabilities"><arg type="as" direction="out"/></method>
  <method name="Notify">
    <arg type="s" direction="in"/><arg type="u" direction="in"/><arg type="s" direction="in"/>
    <arg type="s" direction="in"/><arg type="s" direction="in"/><arg type="as" direction="in"/>
    <arg type="a{sv}" direction="in"/><arg type="i" direction="in"/>
    <arg type="u" direction="out"/>
  </method>
  <method name="CloseNotification"><arg type="u" direction="in"/></method>
  <method name="GetServerInformation">
    <arg type="s" direction="out"/><arg type="s" direction="out"/><arg type="s" direction="out"/><arg type="s" direction="out"/>
  </method>
  <method name="SmokeClick"><arg type="u" direction="in"/></method>
  <signal name="NotificationClosed"><arg type="u"/><arg type="u"/></signal>
  <signal name="ActionInvoked"><arg type="u"/><arg type="s"/></signal>
</interface></node>"""

state = {"next": 0, "connection": None}


def tuple_of(*children):
    array = (ptr * len(children))(*children)
    return new_tuple(array, len(children))


def text(parameters, index):
    value = child(parameters, index)
    result = get_string(value, None).decode("utf-8", "replace")
    unref(value)
    return result


def number(parameters, index):
    value = child(parameters, index)
    result = get_uint32(value)
    unref(value)
    return result


def signal(name, *children):
    emit(state["connection"], None, PATH, NAME, name, tuple_of(*children), None)


@c.CFUNCTYPE(None, ptr, string, string, string, string, ptr, ptr, ptr)
def call(_connection, _sender, _path, _interface, method, parameters, invocation, _data):
    if method == b"GetCapabilities":
        caps = (string * 3)(b"actions", b"body", None)
        reply(invocation, tuple_of(new_strv(caps, 2)))
    elif method == b"Notify":
        replaces = number(parameters, 1)
        if replaces != 0:
            ident = replaces
        else:
            state["next"] += 1
            ident = state["next"]
        print(json.dumps({"id": ident, "summary": text(parameters, 3), "body": text(parameters, 4)}), flush=True)
        reply(invocation, tuple_of(new_uint32(ident)))
    elif method == b"CloseNotification":
        ident = number(parameters, 0)
        reply(invocation, None)
        signal(b"NotificationClosed", new_uint32(ident), new_uint32(3))
    elif method == b"GetServerInformation":
        reply(invocation, tuple_of(new_string(b"conch-smoke"), new_string(b"conch"), new_string(b"1"), new_string(b"1.2")))
    elif method == b"SmokeClick":
        ident = number(parameters, 0)
        reply(invocation, None)
        signal(b"ActionInvoked", new_uint32(ident), new_string(b"default"))
        signal(b"NotificationClosed", new_uint32(ident), new_uint32(2))
    else:
        reply(invocation, None)


connection = bus_get(2, None, None)  # G_BUS_TYPE_SESSION
state["connection"] = connection
node = new_node(XML, None)
vtable = (ptr * 11)(c.cast(call, ptr), None, None)
if not connection or not register(connection, PATH, interface(node, NAME), vtable, None, None, None):
    raise SystemExit("could not register the smoke notification server")
own_name(connection, NAME, 0, None, None, None, None)
run(new_loop(None, 0))
