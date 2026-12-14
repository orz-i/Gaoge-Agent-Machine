"""Two fixed editor entry points, running in the process owning the Tk windows."""

import platform
import re
from tkinter.font import families


class Rejected(Exception):
    """A request rejected before any dispatch, with a usable binding."""


def accept(ok, reason):
    if not ok:
        raise Rejected(reason)


def idle_editor(root, path, draft):
    from idlelib.editor import EditorWindow
    from idlelib.iomenu import IOBinding

    # Use IDLE's real editor, undo stack and save path. Private plain-text
    # drafts have no Python coding cookie or implicit final line terminator.
    class PlainDraft(IOBinding):
        def writefile(self, filename):
            require(filename == str(path), 'IDLE draft destination changed')
            return super().writefile(draft())

        def fixnewlines(self):
            return self.text.get('1.0', 'end-1c')

        def encode(self, chars):
            return chars.encode('utf-8')

    class DraftWindow(EditorWindow):
        IOBinding = PlainDraft

    root.withdraw()
    editor = DraftWindow(root=root, filename=str(path))
    require(editor.good_load and editor.io.filename == str(path), 'IDLE did not open the draft')
    # Expose editing only. The IDE's run, print, shell and arbitrary file
    # commands are outside the isolated editor profile.
    editor.top.configure(menu='')
    return editor


class Editor:
    def __init__(self, screen, app):
        self.screen = screen
        self.path = Path.cwd() / 'note.txt'
        self.draft = None
        self.root = tk.Tk(className='GAMDesktop')
        self.root.report_callback_exception = self.callback_error
        self.root.tk.call('rename', 'send', '')
        self.root.tk.call('tk', 'useinputmethods', 0)
        self.error = None
        self.popup = None
        self.saved = False
        self.idle = None
        if app == 'org.python.idle':
            self.idle = idle_editor(self.root, self.path, self.draft_path)
            self.top, self.text = self.idle.top, self.idle.text
            self.version = platform.python_version()
        else:
            require(app == 'gam.fixture.editor', 'unknown private application')
            self.top = self.root
            self.top.title('GAM Desktop')
            self.text = tk.Text(self.top, wrap='word', undo=True)
            self.text.place(x=8, y=48, relwidth=1, width=-16, relheight=1, height=-56)
            self.version = self.root.tk.call('package', 'present', 'Tk')
        self.app = app
        font = 'Noto Sans CJK SC'
        require(font in families(self.root), 'private CJK font missing')
        self.text.configure(font=(font, 12), exportselection=False)
        self.top.geometry(f'{screen.width}x{screen.height}+0+0')
        self.top.resizable(False, False)
        self.toolbar()
        self.root.update()
        self.main = screen.frame(self.top)
        self.activate(self.top, self.text, (0, 0, screen.width, screen.height))

    def callback_error(self, kind, value, traceback):
        self.error = 'private editor callback failed: ' + kind.__name__

    def close(self):
        if self.draft is not None:
            os.close(self.draft)
        if self.idle:
            # Unregister IDLE's window-list callback before Tk destroys the
            # menus. This disposable draft must never open a save prompt.
            self.idle._close()
        self.root.destroy()

    def toolbar(self):
        bar = tk.Frame(self.top, height=48)
        if self.idle:
            bar.pack(side='top', fill='x', before=self.idle.text_frame)
        else:
            bar.place(x=0, y=0, relwidth=1, height=48)
        self.save_button = tk.Button(bar, text='Save draft', command=self.save)
        self.save_button.place(x=8, y=8, width=120, height=32)
        self.about = tk.Button(bar, text='About', command=self.show_about)
        self.about.place(x=136, y=8, width=96, height=32)

    def activate(self, top, widget, rect):
        # Only the initial editor and our own explicit dialog transitions call
        # this. Losing focus during a check must never acquire it back.
        self.root.update()
        frame = self.screen.frame(top)
        widget.focus_force()
        self.root.update()
        focus = self.screen.conn.get_input_focus().focus
        require(focus and focus != X.PointerRoot and
                focus.id in (top.winfo_id(), frame.id, widget.winfo_id()), 'editor did not take focus')
        self.active, self.rect, self.focus, self.widget = frame, rect, focus.id, widget
        self.screen.watch(self.focus)
        self.screen.watch(frame.id)
        self.screen.watch(widget.winfo_id())
        self.revision = self.screen.changes()

    def show_about(self):
        self.popup = popup = tk.Toplevel(self.top)
        popup.title('About')
        popup.transient(self.top)
        x, y = (self.screen.width - 288) // 2, (self.screen.height - 128) // 2
        popup.geometry(f'288x128+{x}+{y}')
        label = 'Python IDLE' if self.idle else 'GAM Desktop (Tk)'
        tk.Label(popup, text=f'{label} {self.version}').pack(pady=16)
        close = tk.Button(popup, text='Close', command=self.dismiss)
        close.pack()
        for key in ('Return', 'Escape'):
            popup.bind('<' + key + '>', self.dismiss)
        self.activate(popup, close, (x, y, 288, 128))

    def dismiss(self, event=None):
        self.popup.destroy()
        self.popup = None
        self.activate(self.top, self.text, (0, 0, self.screen.width, self.screen.height))
        return 'break'

    def content(self):
        return self.text.get('1.0', 'end-1c')

    def draft_path(self):
        # Pin the first exclusive creation. All later writes, including
        # IDLE's own save routine, must use the same private regular file.
        if self.draft is None:
            self.draft = os.open(self.path, os.O_CREAT | os.O_EXCL | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        original = os.fstat(self.draft)
        require(original.st_nlink == 1 and os.path.samestat(original, self.path.lstat()), 'draft replaced')
        return Path(f'/proc/self/fd/{self.draft}')

    def insert(self, text):
        if not text:
            return
        selection = self.text.tag_ranges('sel')
        start, end = selection or ('insert', 'insert')
        expected = self.text.get('1.0', start) + text + self.text.get(end, 'end-1c')
        if selection:
            self.text.delete(start, end)
        self.text.insert(start, text)
        self.text.see('insert')
        require(self.content() == expected, 'editor text readback mismatch')

    def save(self):
        data = self.content().encode()
        if self.idle:
            require(self.idle.io.filename == str(self.path), 'IDLE file changed')
            self.idle.io.save(None)
            require(self.idle.get_saved(), 'IDLE save failed')
        else:
            self.draft_path().write_bytes(data)
        require(self.draft_path().read_bytes() == data, 'saved draft differs from editor')
        self.saved = True

    def check_tk(self):
        self.root.update()
        require(not self.error, self.error)
        active = self.popup or self.top
        require(self.root.focus_get() is self.widget and self.widget.winfo_viewable() and
                self.widget.winfo_toplevel() is active and self.root.grab_current() is None and
                self.screen.frame(active) == self.active and self.screen.frame(self.top) == self.main,
                'editor focus or window lost')

    def inspect(self):
        revision = self.screen.inspect(self.main, self.active, self.rect, self.focus, self.widget_id)
        require(revision == self.revision, 'window or focus changed outside dispatch')
        x, y, w, h = self.rect
        return dict(**self.screen.identity, appId=self.app, appVersion=self.version,
                    width=self.screen.width, height=self.screen.height, window=self.main.id,
                    active=self.active.id, focus=self.focus, widget=self.widget_id,
                    x=x, y=y, w=w, h=h, revision=revision)

    def validate(self):
        self.check_tk()
        self.widget_id = self.widget.winfo_id()
        with self.screen.locked():
            return self.inspect()

    def target(self, req):
        if 'x' not in req:
            if self.popup:
                accept(req.get('target', req['op']) != 'type', 'dialog does not accept text')
                if 'key' in req:
                    accept(req['key'] in ('Return', 'Escape'), 'unsupported dialog key')
            return None
        hit = self.root.winfo_containing(req['x'], req['y'])
        accept(hit and hit.winfo_toplevel() is (self.popup or self.top), 'click outside active window')
        return hit

    def readback(self, saved, offset):
        data = self.draft_path().read_bytes() if saved else self.content().encode()
        accept(type(offset) is int and 0 <= offset <= len(data), 'invalid readback offset')
        return dict(bytes=len(data), sha256=sha(data), offset=offset,
                    data=base64.b64encode(data[offset:offset + 24576]).decode())


def emit(**fields):
    print(json.dumps(fields, separators=(',', ':')), flush=True)


def pairs(items):
    obj = dict(items)
    require(len(obj) == len(items), 'duplicate control field')
    return obj


def validate_request(req, screen, limit):
    op = req['op']
    target = req.get('target', '') if op == 'check' else op
    fields = {'id', 'op', 'nonce'}
    if op == 'check' and 'target' in req:
        fields.add('target')
        accept(target in ('click', 'key', 'type'), 'invalid check target')
    if target == 'click':
        fields.update(('x', 'y'))
        for name, bound in (('x', screen.width), ('y', screen.height)):
            accept(type(req.get(name)) is int and 0 <= req[name] < bound, 'invalid frame coordinates')
    elif target == 'key':
        fields.add('key')
        accept(isinstance(req.get('key'), str) and re.fullmatch(
            r'[a-z0-9]|Return|Tab|BackSpace|Escape|Left|Right|Up|Down|Home|End|Delete|space', req['key']),
            'unsupported editor key')
    elif op == 'type':
        fields.add('text')
        value = req.get('text')
        accept(isinstance(value, str) and '\0' not in value and len(value.encode()) <= limit,
               'invalid or oversized text batch')
    elif op == 'readback':
        fields.add('source')
        if 'offset' in req:
            fields.add('offset')
        accept(req.get('source') in ('editor', 'saved'), 'invalid readback source')
    elif op not in ('check', 'screenshot', 'stop', 'close'):
        raise Rejected('unknown private desktop operation')
    if op in ('click', 'type', 'key', 'screenshot'):
        fields.add('view')
    accept(fields == req.keys(), 'unexpected private desktop fields')


def stamp(evidence):
    return sha(json.dumps(evidence, sort_keys=True).encode())


class Worker:
    def __init__(self, app, nonce, version, limit, screen):
        self.common = dict(nonce=nonce, workerVersion=version)
        self.limit = limit
        self.screen = screen
        self.editor = Editor(screen, app)
        self.last = 0
        self.dispatched = False

    def state(self):
        evidence = dict(**self.common, **self.editor.validate())
        return dict(evidence=evidence, view=stamp(evidence))

    def perform(self, req):
        op = req['op']
        validate_request(req, self.screen, self.limit)
        if op == 'stop':
            self.screen.release()
        before = self.state()
        if 'view' in req:
            accept(req['view'] == before['view'], 'stale desktop view')
        hit = self.editor.target(req)
        leaf = hit.winfo_id() if hit else None
        self.editor.saved = False
        info = {}
        with self.screen.locked():
            self.editor.inspect()
            if leaf:
                require(self.screen.hit(req['x'], req['y'], self.editor.active) == leaf,
                        'X11 click target mismatch')
            if op == 'click':
                self.dispatched = True
                self.screen.click(req['x'], req['y'], self.editor.active, leaf)
            elif op == 'key':
                self.dispatched = True
                self.screen.press(req['key'])
            elif op == 'screenshot':
                raw = self.screen.pixels()
        if op == 'type':
            # Commit directly to the verified Tk widget, never via a shared
            # clipboard, keymap mutation, IME or an implicit focus target.
            self.dispatched = True
            self.editor.insert(req['text'])
            info['verified'] = bool(req['text'])
        elif op == 'readback':
            saved = req['source'] == 'saved'
            accept(not saved or self.editor.draft is not None, 'draft has not been saved')
            info.update(self.editor.readback(saved, req.get('offset', 0)))
        elif op == 'screenshot':
            png = encode_frame(raw, self.screen.width, self.screen.height)
            info.update(bytes=len(png), sha256=sha(png))
        after = self.state()
        if op == 'screenshot':
            require(after == before, 'target changed during capture')
            size = 24576
            for offset in range(0, len(png), size):
                emit(type='chunk', id=req['id'], chunk=offset // size,
                     data=base64.b64encode(png[offset:offset + size]).decode())
        if hit is self.editor.save_button and op == 'click':
            require(self.editor.saved, 'editor did not confirm save')
            info['verified'] = True
        return dict(**after, **info)

    def handle(self, req):
        require(type(req) is dict and type(req.get('id')) is int and self.last < req['id'] <= 2**53 - 1 and
                type(req.get('op')) is str and req.get('nonce') == self.common['nonce'], 'invalid request identity')
        self.last = req['id']
        self.dispatched = False
        reply = dict(id=self.last, op=req['op'], type='result')
        try:
            result = self.perform(req)
        except Rejected as err:
            emit(**reply, ok=False, error=str(err), delivery='not_delivered',
                 stopped=True, released=self.screen.released(), **self.common)
            return True
        except Exception as err:
            emit(**reply, ok=False, error=str(err), delivery='unknown' if self.dispatched else 'not_delivered',
                 lost=True, stopped=False, released=False, **self.common)
            return False
        if req['op'] == 'screenshot':
            reply['type'] = 'done'
        receipt = dict(**reply, ok=True, stopped=True, released=self.screen.released(), **result)
        require(receipt['released'], 'input release could not be confirmed')
        if req['op'] == 'close':
            self.close_reply = receipt
            return False
        emit(**receipt)
        return True

    def serve(self):
        self.close_reply = None
        emit(type='ready', **self.state())
        buf = b''
        while True:
            os.write(3, b'.')
            if b'\n' not in buf:
                self.editor.root.update()
                if not select.select([0], [], [], 0.2)[0]:
                    continue
                data = os.read(0, 4096)
                require(data, 'desktop PTY closed')
                buf += data
                require(len(buf.split(b'\n', 1)[0]) <= 32768, 'desktop frame too large')
                if b'\n' not in buf:
                    continue
            line, buf = buf.split(b'\n', 1)
            if not self.handle(json.loads(line.decode(), object_pairs_hook=pairs)):
                return


def main():
    width, height, app, nonce, version, limit, worker, manager = sys.argv[1:]
    os.set_blocking(1, True)
    screen = PrivateDisplay(int(width), int(height), int(worker), int(manager))
    session = Worker(app, nonce, version, int(limit), screen)
    try:
        session.serve()
    finally:
        screen.release()
        session.editor.close()
        screen.conn.close()
    if session.close_reply:
        with os.fdopen(4, 'w') as receipt:
            json.dump(session.close_reply, receipt)
    else:
        sys.exit(2)


try:
    main()
except Exception as error:
    emit(type='fatal', error=f'{type(error).__name__}: {error}')
    sys.exit(2)
