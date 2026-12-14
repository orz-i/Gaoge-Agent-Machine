"""Own a single Xvfb and its scratch until the editor and display have exited."""

from contextlib import ExitStack
import ctypes
import json
import os
from pathlib import Path
import select
import shutil
import signal
import stat
import subprocess
import sys
import tempfile


def remove_owned(path, fd):
    # Keep the inode open through the comparison, even if another desktop
    # has already reused this display number. Never remove a replacement.
    original = os.fstat(fd)
    try:
        current = path.lstat()
    except FileNotFoundError:
        if original.st_nlink:
            raise RuntimeError('private desktop path moved: ' + str(path))
        return
    if not os.path.samestat(original, current):
        raise RuntimeError('private desktop path replaced: ' + str(path))
    if stat.S_ISDIR(original.st_mode):
        shutil.rmtree(path)
    else:
        path.unlink()


def pin(cleanup, path, kind):
    fd = os.open(path, os.O_PATH | os.O_NOFOLLOW)
    cleanup.callback(os.close, fd)
    if not kind(os.fstat(fd).st_mode):
        raise RuntimeError('unexpected private desktop file type')
    cleanup.callback(remove_owned, path, fd)
    return path, fd


def private_directory(cleanup, prefix):
    path = Path(tempfile.mkdtemp(prefix=prefix, dir='/tmp'))
    pin(cleanup, path, stat.S_ISDIR)
    return path


def free_display():
    for number in range(99, 199):
        lock = Path(f'/tmp/.X{number}-lock')
        sock = Path(f'/tmp/.X11-unix/X{number}')
        if not os.path.lexists(lock) and not os.path.lexists(sock):
            return f':{number}', lock, sock
    raise RuntimeError('no private display available')


def on_parent_exit(parent, sig):
    # Include the fork-to-prctl race. PR_SET_PDEATHSIG = 1.
    if ctypes.CDLL(None).prctl(1, sig, 0, 0, 0) or os.getppid() != parent:
        raise RuntimeError('cannot bind private process lifetime')


def prepare_server(parent):
    # Single-threaded launcher. End this child if the manager itself dies.
    on_parent_exit(parent, signal.SIGTERM)
    signal.signal(signal.SIGHUP, signal.SIG_DFL)
    signal.signal(signal.SIGUSR1, signal.SIG_IGN)


def stop_server(server, fd, endpoints):
    # No signal by name, display or a PID read from the lock file. A process
    # already gone before shutdown, or requiring SIGKILL, is a failed close.
    exited = bool(select.select([fd], [], [], 0)[0])
    force = False
    if not exited:
        # Xvfb itself unlinks its lock and socket by name on SIGTERM. If
        # either was replaced, bypass that handler and let remove_owned
        # handle only the original, still-pinned inodes.
        try:
            force = any(not os.path.samestat(path.lstat(), os.fstat(pin_fd)) for path, pin_fd in endpoints)
        except OSError:
            force = True
        try:
            signal.pidfd_send_signal(fd, signal.SIGKILL if force else signal.SIGTERM)
        except ProcessLookupError:
            exited = True
    if not select.select([fd], [], [], 0.5)[0]:
        force = True
        signal.pidfd_send_signal(fd, signal.SIGKILL)
        if not select.select([fd], [], [], 1)[0]:
            raise TimeoutError('private Xvfb did not exit')
    status = server.wait()
    if exited or force or status != 0:
        raise RuntimeError(f'unexpected private Xvfb exit: {status}')


def serve(worker, width, height):
    # The PTY kills its whole foreground process group on disconnect. Stay
    # outside that group with pipes only, so we can terminate Xvfb and clean
    # its files even if the PTY disappears before Xvfb signals readiness.
    signal.signal(signal.SIGHUP, signal.SIG_IGN)
    os.setpgid(0, 0)
    # Resume even a stopped cleaner when its parent exits and the control
    # pipe reaches EOF. An orphaned group may also receive SIGHUP.
    on_parent_exit(worker, signal.SIGCONT)
    if os.getsid(0) != worker:
        raise RuntimeError('lost private display supervisor')
    manager = os.getpid()
    with os.fdopen(os.pidfd_open(manager), 'rb', buffering=0) as check:
        signal.pidfd_send_signal(check.fileno(), 0)
    name, lock, sock = free_display()
    with ExitStack() as cleanup:
        home = private_directory(cleanup, 'gam-desktop-')
        auth = private_directory(cleanup, 'xvfb-run.') / 'Xauthority'
        auth.touch(mode=0o600, exist_ok=False)
        os.environ['XAUTHORITY'] = str(auth)
        subprocess.run(['/usr/bin/xauth', 'source', '-'], check=True, timeout=2,
                       input=f'add {name} . {os.urandom(16).hex()}\n'.encode())
        # Xvfb sends its parent SIGUSR1 when ready if that signal is ignored
        # on exec. Use its normal display lock, also used by xvfb-run.
        signals = (signal.SIGUSR1, signal.SIGCHLD)
        signal.pthread_sigmask(signal.SIG_BLOCK, signals)
        server = subprocess.Popen(['/usr/bin/Xvfb', name, '-screen', '0', f'{width}x{height}x24',
                                   '-nolisten', 'tcp', '-auth', str(auth)],
                                  stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                  preexec_fn=lambda: prepare_server(manager))
        try:
            fd = os.pidfd_open(server.pid)
        except OSError:
            # Still a direct, unreaped child. No other process can acquire
            # this PID until wait returns.
            server.terminate()
            server.wait(timeout=1)
            raise
        cleanup.callback(os.close, fd)
        endpoints = []
        try:
            ready = signal.sigtimedwait(signals, 5)
            if ready is None or ready.si_signo != signal.SIGUSR1 or ready.si_pid != server.pid:
                raise RuntimeError('private Xvfb failed to start')
            if lock.read_bytes().strip() != str(server.pid).encode():
                raise RuntimeError('unexpected private Xvfb lock owner')
            endpoints.append(pin(cleanup, lock, stat.S_ISREG))
            endpoints.append(pin(cleanup, sock, stat.S_ISSOCK))
            print(json.dumps(dict(DISPLAY=name, XAUTHORITY=str(auth), HOME=str(home))), flush=True)
            # EOF also follows abrupt loss of Node. A dead server immediately
            # ends the launch, including when no desktop requests are pending.
            if 0 not in select.select([0, fd], [], [], 1860)[0] or os.read(0, 1):
                raise RuntimeError('private display lifetime ended unexpectedly')
        finally:
            stop_server(server, fd, endpoints)


try:
    serve(*map(int, sys.argv[1:]))
except Exception as err:
    print(f'{type(err).__name__}: {err}', file=sys.stderr, flush=True)
    sys.exit(1)
