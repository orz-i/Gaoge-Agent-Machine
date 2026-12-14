"""An independent observer of Xvfb process identities and B's draft, with no X connection."""

import base64
import ctypes
import json
import os
from pathlib import Path
import platform
import select
import struct
import sys
import time
import tty


def xservers():
    result = {}
    for lock in Path('/tmp').glob('.X*-lock'):
        pid = int(lock.read_text())
        proc = Path('/proc', str(pid))
        if not (proc / 'exe').samefile('/usr/bin/Xvfb'):
            raise RuntimeError('unexpected X lock owner')
        name = (proc / 'cmdline').read_bytes().split(b'\0')[1].decode()
        result[name] = pid
    return result


# Collect OPEN as well as CLOSE_WRITE. Separate opens cannot collapse into
# one unread CLOSE_WRITE event when identical bytes are saved twice.
OPEN, CLOSE_WRITE, OVERFLOW = 0x20, 0x08, 0x4000


def observe(directory):
    libc = ctypes.CDLL(None, use_errno=True)
    fd = libc.inotify_init1(os.O_NONBLOCK | os.O_CLOEXEC)
    if fd < 0 or libc.inotify_add_watch(fd, bytes(directory), OPEN | CLOSE_WRITE) < 0:
        raise OSError(ctypes.get_errno(), 'cannot observe draft')
    return fd


def events(fd):
    masks = []
    while True:
        try:
            data = os.read(fd, 16384)
        except BlockingIOError:
            return masks
        pos = 0
        while pos < len(data):
            _, mask, _, size = struct.unpack_from('iIII', data, pos)
            pos += 16
            if mask & OVERFLOW:
                raise RuntimeError('lost inotify events')
            if data[pos:pos+size].rstrip(b'\0') == b'note.txt':
                masks.append(mask)
            pos += size


tty.setraw(0)
home, = Path('/tmp').glob('gam-desktop-*')
draft = home / 'note.txt'
if draft.exists():
    raise RuntimeError('draft already exists before input')
watch = observe(home)
servers = xservers()
server = os.pidfd_open(servers[sys.argv[1]])
print(json.dumps(dict(servers=servers, kernel=platform.release(), arch=platform.machine(),
                      python=platform.python_version())), flush=True)
for line in sys.stdin:
    request = json.loads(line)
    if request == 'finish':
        # The editor keeps one writable fd pinned until shutdown. Closing it
        # emits one last CLOSE_WRITE without a preceding save or new open.
        start = time.monotonic_ns()
        if not select.select([server], [], [], 2)[0]:
            raise RuntimeError('B Xvfb did not exit')
        os.close(server)
        print(json.dumps(dict(events=events(watch), servers=xservers(), removed=not home.exists(),
                              wait=time.monotonic_ns() - start)), flush=True)
        os.close(watch)
        break
    if request != 'read':
        raise RuntimeError('invalid draft request')
    data = base64.b64encode(draft.read_bytes()).decode()
    print(json.dumps(dict(data=data, events=events(watch))), flush=True)
