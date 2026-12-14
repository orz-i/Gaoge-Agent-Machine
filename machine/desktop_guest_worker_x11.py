"""Private Xvfb transport. Concatenated with the editor by Go at build time."""

import base64
import hashlib
import json
import os
from pathlib import Path
import select
import socket
import stat
import struct
import sys
import tkinter as tk
import zlib
from contextlib import contextmanager

from Xlib import X, XK, display
from Xlib.ext import res, xinput, xtest


def require(ok, error):
    if not ok:
        raise RuntimeError(error)


def process_identity(pid, executable, group):
    proc = Path('/proc') / str(pid)
    fields = (proc / 'stat').read_text().rsplit(') ', 1)[1].split()
    require(fields[0] not in ('Z', 'X', 'T', 't') and
            int(fields[2]) == group and int(fields[3]) == os.getsid(0) and
            (proc / 'exe').samefile(executable), 'desktop process identity lost')
    return int(fields[1]), int(fields[19])  # parent and kernel start ticks


def sha(data):
    return hashlib.sha256(data).hexdigest()


def png_chunk(kind, data):
    return struct.pack('!I', len(data)) + kind + data + struct.pack('!I', zlib.crc32(kind + data))


def encode_frame(raw, width, height):
    # The only supported source is the private 24-bit TrueColor Xvfb root.
    require(len(raw) == width * height * 4, 'unexpected framebuffer stride')
    rgb = bytearray(width * height * 3)
    rgb[0::3], rgb[1::3], rgb[2::3] = raw[2::4], raw[1::4], raw[0::4]
    stride = width * 3
    scanlines = b''.join(b'\0' + rgb[i:i + stride] for i in range(0, len(rgb), stride))
    header = struct.pack('!IIBBBBB', width, height, 8, 2, 0, 0, 0)
    return (b'\x89PNG\r\n\x1a\n' + png_chunk(b'IHDR', header) +
            png_chunk(b'IDAT', zlib.compress(scanlines, 2)) + png_chunk(b'IEND', b''))


class PrivateDisplay:
    def __init__(self, width, height, worker, manager):
        self.width, self.height, self.worker, self.manager = width, height, worker, manager
        self.name = os.environ['DISPLAY']
        self.auth = Path(os.environ['XAUTHORITY'])
        self.conn = display.Display('unix/' + self.name)
        self.conn.set_error_handler(self.x_error)
        self.error = None
        self.root = self.conn.screen().root
        self.server = self.peer()
        self.lock = Path(f'/tmp/.X{self.name[1:]}-lock')
        self.sock = Path(f'/tmp/.X11-unix/X{self.name[1:]}')
        require(self.conn.has_extension(xtest.extname) and self.conn.has_extension(res.extname) and
                self.conn.has_extension(xinput.extname) and self.conn.xinput_query_version().major_version == 2,
                'private display needs XTEST, X-Resource and XInput2')
        self.profile = self.scratch()
        self.identity = self.processes()
        self.mapping = self.keymap()
        self.revision = 0
        self.key = None
        self.button = False
        self.root.change_attributes(event_mask=X.SubstructureNotifyMask)
        info = self.conn.display.info
        screen = self.conn.screen()
        require(self.conn.screen_count() == 1 and screen.root_depth == 24 and
                info.image_byte_order == X.LSBFirst and any(
                    v.visual_id == screen.root_visual and v.visual_class == X.TrueColor and
                    (v.red_mask, v.green_mask, v.blue_mask) == (0xff0000, 0xff00, 0xff)
                    for d in screen.allowed_depths for v in d.visuals), 'unsupported private display')

    def x_error(self, error, request):
        self.error = type(error).__name__

    def peer(self):
        sock = self.conn.display.socket
        require(sock.family == socket.AF_UNIX and self.conn.get_display_name() == 'unix/' + self.name,
                'unexpected X11 transport')
        return struct.unpack('3i', sock.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))[0]

    def scratch(self):
        home = Path(os.environ['HOME'])
        paths = (home, self.auth.parent, self.auth)
        profile, folder, token = (p.lstat() for p in paths)
        require(Path.cwd() == home and stat.S_ISDIR(profile.st_mode) and stat.S_ISDIR(folder.st_mode) and
                stat.S_ISREG(token.st_mode) and token.st_nlink == 1 and 0 < token.st_size < 4096 and
                all(s.st_mode & 0o077 == 0 for s in (profile, folder, token)),
                'private profile lost')
        lock, sock = self.lock.lstat(), self.sock.lstat()
        require(stat.S_ISREG(lock.st_mode) and 0 < lock.st_size <= 32 and self.lock.read_bytes().strip() == str(self.server).encode() and
                stat.S_ISSOCK(sock.st_mode), 'private Xvfb endpoints lost')
        return profile.st_ino, folder.st_ino, token.st_ino, sha(self.auth.read_bytes()), lock.st_ino, sock.st_ino

    def input_domain(self, start):
        devices = self.conn.xinput_query_device(xinput.AllDevices).devices
        mapping = {d.name: (d.deviceid, d.use, d.attachment, d.enabled) for d in devices}
        names = {'Virtual core pointer', 'Virtual core keyboard', 'Virtual core XTEST pointer',
                 'Virtual core XTEST keyboard', 'Xvfb mouse', 'Xvfb keyboard'}
        require(len(devices) == len(names) and names == mapping.keys() and all(d.enabled for d in devices),
                'unexpected private XInput devices')
        pointer, keyboard = mapping['Virtual core pointer'][0], mapping['Virtual core keyboard'][0]
        for d in devices:
            target = pointer if d.use in (xinput.MasterKeyboard, xinput.SlavePointer) else keyboard
            require(d.attachment == target, 'unexpected XInput attachment')
        return sha(json.dumps([self.name, self.server, start, mapping], sort_keys=True).encode())

    def keymap(self):
        info = self.conn.display.info
        return (self.conn.get_keyboard_mapping(info.min_keycode, info.max_keycode - info.min_keycode + 1),
                self.conn.get_modifier_mapping(), self.conn.get_pointer_mapping())

    def processes(self):
        parent, start = process_identity(os.getpid(), '/usr/bin/python3.11', self.worker)
        _, worker_start = process_identity(self.worker, '/usr/local/bin/node', self.worker)
        launcher, manager_start = process_identity(self.manager, '/usr/bin/python3.11', self.manager)
        owner, server_start = process_identity(self.server, '/usr/bin/Xvfb', self.manager)
        argv = Path(f'/proc/{self.server}/cmdline').read_bytes().rstrip(b'\0').decode().split('\0')
        args = [self.name, '-screen', '0', f'{self.width}x{self.height}x24', '-nolisten', 'tcp']
        require(parent == launcher == self.worker == os.getsid(0) and owner == self.manager and
                self.peer() == self.server and argv[1:] == args + ['-auth', str(self.auth)] and
                self.profile == self.scratch(), 'Xvfb launch identity lost')
        return dict(pid=os.getpid(), start=start, workerPid=self.worker, workerStart=worker_start,
                    managerPid=self.manager, managerStart=manager_start,
                    serverPid=self.server, serverStart=server_start, display=self.name, root=self.root.id,
                    input=self.input_domain(server_start))

    def clients(self):
        # X-Resource v1.2 obtains the PID from the local connection. Client
        # properties such as _NET_WM_PID and titles are self-reported.
        clients = [c for c in self.conn.res_query_clients().clients if c.resource_base]
        specs = [dict(client=c.resource_base, mask=res.LocalClientPIDMask) for c in clients]
        ids = self.conn.res_query_client_ids(specs).ids
        require(len(ids) == len(clients) and
                {i.spec.client for i in ids} == {c.resource_base for c in clients} and
                all(list(i.value) == [os.getpid()] for i in ids), 'foreign X11 client')
        return clients

    def watch(self, window):
        self.window(window).change_attributes(event_mask=X.FocusChangeMask | X.StructureNotifyMask)

    def window(self, xid):
        return self.conn.create_resource_object('window', xid)

    def geometry(self, window):
        g = window.get_geometry()
        require(g.root == self.root and not g.border_width and
                window.get_attributes().map_state == X.IsViewable, 'window is not visible')
        return g.x, g.y, g.width, g.height

    def frame(self, widget):
        inner = self.window(widget.winfo_id())
        frame = inner.query_tree().parent
        require(frame.query_tree().parent == self.root, 'unexpected window parent')
        return frame

    def changes(self):
        self.conn.sync()
        while self.conn.pending_events():
            event = self.conn.next_event()
            # XTEST may notify when switching virtual devices with identical
            # mappings. Re-read the actual server tables in that case.
            if event.type == X.MappingNotify:
                require(self.mapping == self.keymap(), 'private input mapping changed')
            if event.type in (X.FocusIn, X.FocusOut, X.ConfigureNotify, X.ReparentNotify,
                              X.UnmapNotify, X.MapNotify, X.DestroyNotify):
                self.revision += 1
        require(self.error is None, 'X11 request failed: ' + str(self.error))
        return self.revision

    def hit(self, x, y, frame):
        # Follow the server's stacking order through every child, including
        # input-only overlays. The leaf must also be a known Tk widget.
        current = self.root.translate_coords(self.root, x, y).child
        if current != frame:
            return None
        for _ in range(16):
            child = current.translate_coords(self.root, x, y).child
            if not child:
                return current.id
            current = child
        raise RuntimeError('unexpected window nesting')

    def released(self):
        return (not self.key and not self.button and not any(self.conn.query_keymap()) and
                self.root.query_pointer().mask == 0)

    def release(self):
        if self.key:
            xtest.fake_input(self.conn, X.KeyRelease, self.key)
            self.key = None
        if self.button:
            xtest.fake_input(self.conn, X.ButtonRelease, 1)
            self.button = False
        self.conn.sync()

    @contextmanager
    def locked(self):
        # The Tk connection must never be called under this grab. Both the
        # hit test and the paired XTEST events use the very same X connection.
        self.conn.grab_server()
        try:
            yield
        finally:
            try:
                self.release()
            finally:
                self.conn.ungrab_server()
                self.conn.sync()

    def inspect(self, main, active, rect, expected_focus, widget):
        require(self.identity == self.processes(), 'desktop process changed')
        clients = self.clients()
        screen = (0, 0, self.width, self.height)
        require(self.geometry(self.root) == self.geometry(main) == screen and
                self.geometry(active) == rect, 'desktop geometry changed')
        visible = [w for w in self.root.query_tree().children if w.get_attributes().map_state == X.IsViewable]
        require(visible == ([main] if active == main else [main, active]), 'unexpected visible window')
        focus = self.conn.get_input_focus().focus
        require(focus and focus != X.PointerRoot and focus.id == expected_focus, 'X11 focus lost')
        for xid in (main.id, active.id, focus.id, widget):
            require(any(xid & ~c.resource_mask == c.resource_base for c in clients), 'window owner lost')
        require(self.conn.get_pointer_mapping()[0] == 1, 'private left button remapped')
        require(self.released(), 'input not released')
        return self.changes()

    def click(self, x, y, frame, leaf):
        xtest.fake_input(self.conn, X.MotionNotify, root=self.root, x=x, y=y)
        pos = self.root.query_pointer()
        require((pos.root_x, pos.root_y) == (x, y) and self.hit(x, y, frame) == leaf,
                'private pointer did not reach target')
        self.button = True
        xtest.fake_input(self.conn, X.ButtonPress, 1)

    def press(self, name):
        sym = XK.string_to_keysym(name)
        code = self.conn.keysym_to_keycode(sym)
        require(code and self.conn.get_keyboard_mapping(code, 1)[0][0] == sym,
                'unavailable key mapping')
        self.key = code
        xtest.fake_input(self.conn, X.KeyPress, code)

    def pixels(self):
        image = self.root.get_image(0, 0, self.width, self.height, X.ZPixmap, 0xffffffff)
        require(image.depth == 24 and image.visual == self.conn.screen().root_visual,
                'framebuffer format changed')
        return image.data
