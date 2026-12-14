"""A dedicated XTEST sender, Tk receiver and X11 event observer in the test guest."""

import hashlib
import json
import os
from pathlib import Path
import socket
import struct
import sys
import time
import tkinter as tk
import tty

from Xlib import X, XK, display
from Xlib.ext import randr, xtest


def emit(**fields):
    print(json.dumps(fields, separators=(',', ':'), ensure_ascii=False), flush=True)


def digest(value):
    return hashlib.sha256(repr(value).encode()).hexdigest()


def open_display():
    # Only the Xvfb started by this invocation of xvfb-run, on a local socket.
    if os.environ['DISPLAY'] != ':99' or not Path('/.dockerenv').is_file():
        raise RuntimeError('requires the dedicated Docker test display')
    conn = display.Display('unix/:99')
    sock = conn.display.socket
    pid = struct.unpack('3i', sock.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))[0]
    if (sock.family != socket.AF_UNIX or not Path(f'/proc/{pid}/exe').samefile('/usr/bin/Xvfb')
            or int(Path('/tmp/.X99-lock').read_text()) != pid):
        raise RuntimeError('unexpected X11 server')
    return conn, pid


def keyboard(conn):
    # Install two Unicode keysyms once before measurement. Every character,
    # including the two Han characters, then traverses the X server and Tk's
    # normal Text key binding. No IME, clipboard paste or widget insertion.
    info = conn.display.info
    mapping = conn.get_keyboard_mapping(info.min_keycode, info.max_keycode - info.min_keycode + 1)
    unused = [i for i, row in enumerate(mapping, info.min_keycode) if not any(row)]
    codes = {c: conn.keysym_to_keycode(ord(c)) for c in 'a0123456789z'}
    codes['\n'] = conn.keysym_to_keycode(XK.string_to_keysym('Return'))
    for char in '中文':
        code = unused.pop()
        sym = 0x01000000 | ord(char)
        conn.change_keyboard_mapping(code, [(sym, sym)])
        if conn.get_keyboard_mapping(code, 1)[0][0] != sym:
            raise RuntimeError('could not install test key')
        codes[char] = code
    return codes


class Seat:
    def __init__(self):
        self.x, self.pid = open_display()
        self.x.set_error_handler(self.xerror)
        self.errors = []
        self.root = self.x.screen().root
        self.codes = keyboard(self.x)
        self.cover = self.root.create_window(40, 50, 200, 90, 0, X.CopyFromParent,
                                             override_redirect=True, background_pixel=0)
        self.cover.map()
        self.x.sync()
        self.app = tk.Tk()
        self.app.geometry('800x600+0+0')
        self.app.configure(background='#ff00ff')
        self.app.report_callback_exception = self.callback_error
        self.text = tk.Text(self.app, wrap='none', exportselection=False,
                            font=('Noto Sans CJK SC', 14), padx=8, pady=8)
        self.text.place(x=32, y=32, width=736, height=536)
        self.app.update()
        self.text.focus_force()
        self.app.clipboard_clear()
        self.app.clipboard_append('seat-a-剪贴板')
        self.clipboard = self.x.intern_atom('CLIPBOARD')
        self.app.update()
        self.focus = self.x.get_input_focus().focus
        self.frame = self.x.create_resource_object('window', self.app.winfo_id()).query_tree().parent
        self.root.change_attributes(event_mask=X.SubstructureNotifyMask | X.StructureNotifyMask |
                                     X.PropertyChangeMask)
        self.frame.change_attributes(event_mask=X.VisibilityChangeMask | X.FocusChangeMask)
        if self.focus != self.frame:
            self.focus.change_attributes(event_mask=X.FocusChangeMask)
        self.root.xrandr_select_input(randr.RRScreenChangeNotifyMask | randr.RRCrtcChangeNotifyMask |
                                      randr.RROutputChangeNotifyMask)
        self.x.xfixes_query_version()
        # All three selection-owner notifications, including owner destruction.
        self.x.xfixes_select_selection_input(self.root, self.clipboard, 7)
        self.events = []
        self.move(360, 380)
        self.send(X.KeyPress, self.x.keysym_to_keycode(XK.XK_Shift_L))
        self.send(X.KeyRelease, self.x.keysym_to_keycode(XK.XK_Shift_L))
        self.x.sync()
        self.changes()  # Discard setup notifications only.
        widget = self.x.create_resource_object('window', self.text.winfo_id())
        widget.change_attributes(event_mask=X.EnterWindowMask | X.LeaveWindowMask)
        for event in ('KeyPress', 'KeyRelease', 'ButtonPress', 'ButtonRelease', 'Motion'):
            self.text.bind('<' + event + '>', self.record, add='+')

    def xerror(self, error, request):
        self.errors.append(str(error))

    def callback_error(self, kind, value, traceback):
        self.errors.append(f'{kind.__name__}: {value}')

    def record(self, event):
        kind = int(event.type)
        code = event.keycode if kind in (X.KeyPress, X.KeyRelease) else event.num
        self.events.append([kind, 0 if kind == X.MotionNotify else code, event.state,
                            event.x_root, event.y_root])

    def changes(self):
        self.x.sync()
        events = []
        while self.x.pending_events():
            event = self.x.next_event()
            window = getattr(event, 'window', None)
            events.append(dict(at=time.monotonic_ns(), kind=type(event).__name__,
                               window=getattr(window, 'id', 0), state=getattr(event, 'state', 0)))
        if self.errors:
            raise RuntimeError(self.errors)
        return events

    def state(self):
        self.app.update()
        info = self.x.display.info
        mapping = self.x.get_keyboard_mapping(info.min_keycode, info.max_keycode - info.min_keycode + 1)
        buttons = self.x.get_pointer_mapping()
        res = self.root.xrandr_get_screen_resources_current()
        crtcs = [self.x.xrandr_get_crtc_info(c, res.config_timestamp) for c in res.crtcs]
        layout = [[c.x, c.y, c.width, c.height, c.rotation, c.mode, *c.outputs] for c in crtcs]
        tree = self.root.query_tree()
        stack = [w.id for w in tree.children if w.get_attributes().map_state == X.IsViewable]
        marker = self.root.get_image(8, 8, 16, 16, X.ZPixmap, 0xffffffff)
        pointer = self.root.query_pointer()
        g = self.root.get_geometry()
        return dict(focus=self.x.get_input_focus().focus.id, textFocus=self.app.focus_get() == self.text,
                    stack=stack, screen=[self.x.screen_count(), g.width, g.height, g.depth], layout=layout,
                    bitmap=bytes(self.x.query_keymap()).hex(), mask=pointer.mask,
                    mapping=digest((mapping, self.x.get_modifier_mapping(), buttons)),
                    clipboard=self.app.clipboard_get(), owner=self.x.get_selection_owner(self.clipboard).id,
                    magenta=sum(marker.data[i:i+3] == b'\xff\x00\xff' for i in range(0, len(marker.data), 4)))

    def flash(self):
        # No polling, Tk update or event drain between these two changes.
        start = time.monotonic_ns()
        self.cover.configure(stack_mode=X.Above)
        self.cover.set_input_focus(X.RevertToParent, X.CurrentTime)
        if self.x.get_input_focus().focus != self.cover:
            raise RuntimeError('negative control did not acquire focus')
        time.sleep(.002)
        self.focus.set_input_focus(X.RevertToParent, X.CurrentTime)
        self.cover.configure(stack_mode=X.Below)
        self.x.sync()
        return time.monotonic_ns() - start

    def send(self, kind, detail=0, **coords):
        xtest.fake_input(self.x, kind, detail, **coords)
        self.x.sync()
        self.app.update()

    def key(self, char):
        self.send(X.KeyPress, self.codes[char])
        self.send(X.KeyRelease, self.codes[char])
        time.sleep(.001)

    def move(self, x, y, mask=0):
        self.send(X.MotionNotify, root=self.root, x=x, y=y)
        pos = self.root.query_pointer()
        if (pos.root_x, pos.root_y, pos.mask) != (x, y, mask):
            raise RuntimeError('unexpected pointer position or buttons')
        time.sleep(.002)

    def drag(self):
        # Select the whole marker up to its final "z", then click beyond it
        # to collapse the selection and put the caret back at the end.
        x, y, _, height = self.text.bbox('insert linestart')
        end, _, width, _ = self.text.bbox('insert -1c')
        left = self.text.winfo_rootx() + x
        right = self.text.winfo_rootx() + end
        row = self.text.winfo_rooty() + y + height // 2
        self.move(left, row)
        self.send(X.ButtonPress, 1)
        self.move((left + right) // 2, row, X.Button1Mask)
        self.move(right, row, X.Button1Mask)
        self.send(X.ButtonRelease, 1)
        selection = self.text.get('sel.first', 'sel.last')
        self.move(right + width + 12, row)
        self.send(X.ButtonPress, 1)
        self.send(X.ButtonRelease, 1)
        return selection

    def run(self):
        emit(pid=self.pid, frame=self.frame.id, cover=self.cover.id, codes=self.codes,
             state=self.state(), tk=self.app.tk.call('package', 'present', 'Tk'))
        for line in sys.stdin:
            request = json.loads(line)
            if request == 'finish':
                emit(state=self.state(), editor=self.text.get('1.0', 'end-1c'),
                     events=self.events, changes=self.changes())
                return
            start = time.monotonic_ns()
            flash = self.flash() if request['flash'] else 0
            for char in request['marker']:
                self.key(char)
            selection = self.drag()
            self.key('\n')
            emit(start=start, flash=flash, selection=selection, events=self.events,
                 state=self.state(), changes=self.changes(), end=time.monotonic_ns())
            self.events.clear()
        raise RuntimeError('missing finish')


tty.setraw(0)
seat = Seat()
try:
    seat.run()
finally:
    seat.app.destroy()
    seat.x.close()
