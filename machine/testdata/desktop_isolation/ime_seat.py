"""Drive only the test container's :99. GTK and IBus handle all text input."""

import json
import os
from pathlib import Path
import socket
import struct
import subprocess
import sys
import time
import tty


def emit(**fields):
    print(json.dumps(fields, ensure_ascii=False, separators=(',', ':')), flush=True)


if (not Path('/.dockerenv').is_file() or os.environ.get('DISPLAY') != ':99' or
        os.environ.get('GDK_BACKEND') != 'x11' or not os.environ.get('DBUS_SESSION_BUS_ADDRESS')):
    raise RuntimeError('requires the dedicated Docker test display and D-Bus session')

from Xlib import X, XK, display
from Xlib.ext import xinput, xtest

x = display.Display('unix/:99')
sock = x.display.socket
pid = struct.unpack('3i', sock.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))[0]
if (sock.family != socket.AF_UNIX or not Path(f'/proc/{pid}/exe').samefile('/usr/bin/Xvfb')
        or int(Path('/tmp/.X99-lock').read_text()) != pid):
    raise RuntimeError('unexpected X11 server')

import gi

gi.require_version('IBus', '1.0')
gi.require_version('Gtk', '3.0')
gi.require_version('GdkX11', '3.0')
from gi.repository import GLib, GObject, Gtk, GdkX11, IBus


def until(condition, what):
    deadline = time.monotonic() + 4
    context = GLib.MainContext.default()
    while True:
        while context.pending():
            context.iteration(False)
        if condition():
            return
        if time.monotonic() > deadline:
            raise RuntimeError((what, events))
        time.sleep(.001)


def record(kind, text, **fields):
    events.append(dict(at=time.monotonic_ns(), kind=kind, text=text, **fields))


def commit(ctx, value):
    # GtkIMMulticontext also relays this signal. Count it once at the IBus module.
    if ctx.__gtype__.name == 'IBusIMContext':
        record('commit', value)
    return True


class Panel(IBus.PanelService):
    # Read the engine's panel signals. The only way to select a candidate
    # here is a key through the X server, just as for the rest of the line.
    def do_update_auxiliary_text(self, text, visible):
        if visible:
            record('pinyin', text.get_text())

    def do_update_lookup_table(self, table, visible):
        if visible:
            candidates = [table.get_candidate(i).get_text()
                          for i in range(min(table.get_number_of_candidates(), table.get_page_size()))]
            record('lookup', '', candidates=candidates, cursor=table.get_cursor_pos())


def press(name):
    code = codes[name]
    xtest.fake_input(x, X.KeyPress, code)
    xtest.fake_input(x, X.KeyRelease, code)
    read_keys()


def read_keys():
    x.sync()
    while x.pending_events():
        ev = x.next_event()
        # Xvfb announces the initial map on the first XTEST key. Verify it.
        if ev.type == X.MappingNotify and keyboard() == initial_map:
            continue
        if (ev.type != 35 or ev.evtype not in (xinput.KeyPress, xinput.KeyRelease)
                or ev.data.event != focus or ev.data.mods.effective_mods or ev.data.flags):
            raise RuntimeError(('focus or input changed', ev))
        record('press' if ev.evtype == xinput.KeyPress else 'release', names[ev.data.detail],
               code=ev.data.detail, server=ev.data.time)


def keyboard():
    info = x.display.info
    return x.get_keyboard_mapping(info.min_keycode, info.max_keycode - info.min_keycode + 1)


def watermark():
    marker = x.screen().root.get_image(8, 8, 16, 16, X.ZPixmap, 0xffffffff)
    return sum(marker.data[i:i+3] == b'\xff\x00\xff' for i in range(0, len(marker.data), 4))


def compose():
    for key in 'zhongwen':
        start = len(events)
        press(key)
        until(lambda: {'preedit', 'pinyin', 'lookup'} <= {e['kind'] for e in events[start:]}, key)


def line(index, cancel):
    start = time.monotonic_ns()
    for digit in f'{index:05d}':
        n = len(events)
        press(digit)
        until(lambda: any(e['kind'] == 'insert' for e in events[n:]), 'number')
    compose()
    if cancel:
        n = len(events)
        press('Escape')
        until(lambda: any(e['kind'] == 'preedit' and not e['text'] for e in events[n:]), 'cancel')
        compose()
    n = len(events)
    press('space')
    until(lambda: {'commit', 'insert', 'preedit'} <= {e['kind'] for e in events[n:]}, 'selection')
    n = len(events)
    press('Return')
    until(lambda: any(e['kind'] == 'insert' for e in events[n:]), 'return')
    if (not text.has_focus() or x.get_input_focus().focus != focus or any(x.query_keymap())
            or bus.get_global_engine().get_name() != 'libpinyin'):
        raise RuntimeError(('focus, keyboard or engine changed', text.has_focus(),
                            x.get_input_focus().focus, x.query_keymap(), bus.get_global_engine().get_name(), events))
    read_keys()
    emit(start=start, events=events, magenta=watermark(), end=time.monotonic_ns())
    events.clear()


if os.isatty(0):
    tty.setraw(0)
events = []
codes = {k: x.keysym_to_keycode(XK.string_to_keysym(k))
         for k in [*'0123456789zhongwe', 'Escape', 'space', 'Return']}
names = {code: key for key, code in codes.items()}
initial_map = keyboard()
IBus.init()
bus = IBus.Bus.new()
until(bus.is_connected, 'IBus connection')
panel = Panel(connection=bus.get_connection(), object_path=IBus.PATH_PANEL)
bus.request_name(IBus.SERVICE_PANEL, 0)
if not bus.set_global_engine('libpinyin'):
    raise RuntimeError('could not select libpinyin')
window = Gtk.Window()
window.set_default_size(800, 600)
window.set_border_width(32)
css = Gtk.CssProvider()
css.load_from_data(b'window { background-color: #ff00ff; }')
window.get_style_context().add_provider(css, Gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
text = Gtk.TextView()
buf = text.get_buffer()
scroll = Gtk.ScrolledWindow()
scroll.add(text)
window.add(scroll)
window.show_all()
text.grab_focus()
window.get_display().sync()
focus = x.create_resource_object('window', window.get_window().get_xid())
focus.set_input_focus(X.RevertToParent, X.CurrentTime)
x.sync()
until(lambda: text.has_focus() and watermark() == 256, 'GTK focus and A marker')
x.xinput_query_version()
focus.xinput_select_events([(xinput.AllMasterDevices, xinput.KeyPressMask | xinput.KeyReleaseMask)])
focus.change_attributes(event_mask=X.FocusChangeMask)
x.sync()
bus.set_watch_ibus_signal(True)
bus.connect('global-engine-changed', lambda bus, value: record('engine-change', value))
text.connect('preedit-changed', lambda view, value: record('preedit', value))
buf.connect('insert-text', lambda buf, it, value, size: record('insert', value))
GObject.add_emission_hook(Gtk.IMContext, 'commit', commit)
versions = subprocess.check_output(['dpkg-query', '-W', 'ibus', 'ibus-libpinyin', 'ibus-gtk3',
                                    'libgtk-3-0'], text=True)
emit(pid=pid, focus=focus.id, versions=versions, engine=bus.get_global_engine().get_name(), codes=codes,
     magenta=watermark())
for index, raw in enumerate(sys.stdin, 1):
    request = json.loads(raw)
    if request == 'finish':
        until(lambda: True, 'drain')
        read_keys()
        emit(editor=buf.get_text(*buf.get_bounds(), True), events=events, magenta=watermark())
        break
    if request not in ('type', 'cancel'):
        raise RuntimeError('invalid input request')
    line(index, request == 'cancel')
window.destroy()
bus.exit(False)
