"""A minimal StatusNotifier watcher on the smoke test's private session bus.

Xvfb has no panel. This watcher registers a host and reports the item Electron
exports so the smoke test can check its real D-Bus menu. It uses the GLib that
the isolated keyring already needs, through Python's standard library.
"""

import ctypes as c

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
child = bind(glib, "g_variant_get_child_value", ptr, ptr, c.c_size_t)
variant_string = bind(glib, "g_variant_get_string", string, ptr, ptr)
unref = bind(glib, "g_variant_unref", None, ptr)
boolean = bind(glib, "g_variant_new_boolean", ptr, c.c_int)
integer = bind(glib, "g_variant_new_int32", ptr, c.c_int)
new_loop = bind(glib, "g_main_loop_new", ptr, ptr, c.c_int)
run = bind(glib, "g_main_loop_run", None, ptr)

NAME = b"org.kde.StatusNotifierWatcher"
XML = b"""<node><interface name="org.kde.StatusNotifierWatcher">
  <method name="RegisterStatusNotifierItem"><arg type="s" direction="in"/></method>
  <property name="IsStatusNotifierHostRegistered" type="b" access="read"/>
  <property name="ProtocolVersion" type="i" access="read"/>
</interface></node>"""


@c.CFUNCTYPE(None, ptr, string, string, string, string, ptr, ptr, ptr)
def call(_connection, sender, _path, _interface, _method, parameters, invocation, _data):
    value = child(parameters, 0)
    item = variant_string(value, None)
    if item.startswith(b"/"):
        name, path = sender, item
    else:
        name, path = item, b"/StatusNotifierItem"
    print(name.decode(), path.decode(), flush=True)
    unref(value)
    reply(invocation, None)


@c.CFUNCTYPE(ptr, ptr, string, string, string, string, ptr, ptr)
def get_property(_connection, _sender, _path, _interface, prop, _error, _data):
    if prop == b"IsStatusNotifierHostRegistered":
        return boolean(1)
    return integer(0)


connection = bus_get(2, None, None)  # G_BUS_TYPE_SESSION
node = new_node(XML, None)
vtable = (ptr * 11)(c.cast(call, ptr), c.cast(get_property, ptr), None)
if not connection or not register(connection, b"/StatusNotifierWatcher", interface(node, NAME), vtable, None, None, None):
    raise SystemExit("could not register the smoke tray watcher")
own_name(connection, NAME, 0, None, None, None, None)
run(new_loop(None, 0))
