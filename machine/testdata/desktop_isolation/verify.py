"""Recheck saved test data offline with Python 3. No Docker, display or Tk access."""

import base64
from collections import Counter
import json
from pathlib import Path
import struct
import sys
import zlib


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def records(path):
    return [json.loads(line) for line in path.read_text(encoding='utf-8').splitlines()]


def seat(directory):
    first, *rounds, last = records(directory / 'seat.jsonl')
    base = first['state']
    require(base['textFocus'] and base['focus'] and base['stack'] == [first['cover'], first['frame']]
            and base['screen'] == [1, 800, 600, 24] and len(base['layout']) == 1
            and base['magenta'] == 256 and base['clipboard'] == 'seat-a-剪贴板' and base['owner']
            and base['bitmap'] == '00' * 32 and base['mask'] == 0, 'incomplete A baseline')
    expected = []
    previous = 0
    for n, r in enumerate(rounds, 1):
        marker = f'a{n:05d}中文z\n'
        expected.append(marker)
        require(previous < r['start'] < r['end'] and r['state'] == base
                and r['selection'] == marker[:-2], f'A state or selection at {n}')
        previous = r['end']
        events = r['events']
        keys = [[edge, first['codes'][ch], 0] for ch in marker for edge in (2, 3)]
        pointer = [[6, 0, 0], [4, 1, 0], [6, 0, 256], [6, 0, 256],
                   [5, 1, 256], [6, 0, 0], [4, 1, 0], [5, 1, 256]]
        require([e[:3] for e in events] == keys[:-2] + pointer + keys[-2:], f'A events at {n}')
        drag = events[-10:-2]
        left, right, end = (drag[i][3] for i in (0, 3, 5))
        require(len({e[4] for e in drag}) == 1 and 32 < left < right < end < 768
                and [e[3] for e in drag] == [left, left, (left+right)//2, right, right, end, end, end],
                f'A pointer at {n}')
        if directory.name == 'focus_restore' and n == 6:
            changes = r['changes']
            require(0 < r['flash'] < 50_000_000 and
                    [e['kind'] for e in changes if e['window'] == base['focus'] and e['kind'].startswith('Focus')]
                    == ['FocusOut', 'FocusIn'] and
                    [e['state'] for e in changes if e['window'] == first['frame'] and e['kind'] == 'VisibilityNotify']
                    == [1, 0], 'missed the brief focus loss and occlusion')
            print(f"  restored after {r['flash']/1e6:.3f} ms, {[e['kind'] for e in changes]}")
        else:
            require(not r['changes'] and not r['flash'], f'A interference at {n}')
    require(rounds and last['state'] == base and not last['changes'] and not last['events']
            and last['editor'] == ''.join(expected), 'A final readback')
    print(f'  A received {len(rounds)} numbered lines and drags')
    return first['pid'], len(rounds)


def pixels(path):
    # The xvfb-1 encoder emits one RGB IDAT with unfiltered scan lines.
    data = path.read_bytes()
    require(data[:8] == b'\x89PNG\r\n\x1a\n' and data[12:16] == b'IHDR'
            and struct.unpack_from('>II5B', data, 16) == (640, 480, 8, 2, 0, 0, 0)
            and data[37:41] == b'IDAT', f'unexpected B frame format {path}')
    size, = struct.unpack_from('>I', data, 33)
    raw = zlib.decompress(data[41:41+size])
    require(len(raw) == 1921*480 and not any(raw[::1921]), 'invalid B scan lines')
    rows = [raw[i+1:i+1921] for i in range(0, len(raw), 1921)]
    require(all(b'\xff\x00\xff' * 16 not in row for row in rows), 'A watermark in B')
    return rows


def guest(directory, pid, count):
    first, *saves, last = records(directory / 'draft.jsonl')
    require(len(set(first['servers'].values())) == 2 and first['servers'][':99'] == pid
            and last['servers'] == {':99': pid} and last['events'] == [8]
            and last['removed'] and len(saves) == 8, 'Xvfb or draft lifecycle')
    draft = b''
    for n, save in enumerate(saves, 1):
        draft += f'b{n:05d}私有\n'.encode()
        require(save['events'].count(8) == 1 and base64.b64decode(save['data'], validate=True) == draft,
                f'wrong B data or save count at {n}')
    trace = json.loads((directory / 'intervals.json').read_text(encoding='utf-8'))
    spans, rounds = trace['Actions'], trace['Seat']
    require(len(rounds) == count and rounds[0][1] < 0 and rounds[-1][0] > spans[-1]['Frame']
            and all(a < b for a, b in rounds) and all(b <= c < d <= b + 10**9
                for (_, b), (c, d) in zip(rounds, rounds[1:])), 'incomplete A timeline')
    require([s['Kind'] for s in spans] == ['click'] + ['type', 'save', 'popup', 'dismiss'] * len(saves),
            'incomplete B timeline')
    previous = trace['FirstFrame']
    require(previous > 0 and trace['PeakBytes'] > 0, 'missing metrics')
    before = pixels(directory / 'frame-00.png')
    samples, overlap = [], Counter()
    for i, span in enumerate(spans, 1):
        kind = span['Kind']
        start, applied, frame = span['Start'], span['Applied'], span['Frame']
        require(previous <= start < applied < frame, f'invalid B action {i}')
        previous = frame
        overlap[kind] += sum(start < a < b < applied for a, b in rounds)
        after = pixels(directory / f'frame-{i:02d}.png')
        if kind in ('type', 'popup', 'dismiss'):
            top, bottom, left, right, minimum = (48, 432, 8, 600, 120) if kind == 'type' else (176, 304, 176, 464, 2000)
            changes = sum(before[y][x:x+3] != after[y][x:x+3] for y in range(top, bottom)
                          for x in range(3*left, 3*right, 3))
            require(changes >= minimum, f'no visible B effect for {kind} at {i}')
            samples.append(frame-start)
        before = after
    require(all(overlap[k] for k in ('type', 'save', 'popup', 'dismiss')), 'no complete A round during B Action')
    print(f'  A rounds within B Action calls {dict(overlap)}')
    p95 = sorted(samples)[(len(samples)*95-1)//100]
    print(f"  B saved {len(saves)} times, first {trace['FirstFrame']/1e6:.2f} ms, "
          f"p95 {p95/1e6:.2f} ms (n={len(samples)}), peak {trace['PeakBytes']} bytes")


def main(root):
    cases = ['baseline', 'focus_restore', 'gam.fixture.editor', 'org.python.idle']
    package = 'github.com/orz-i/Gaoge-Agent-Machine/machine'
    test = 'TestDockerDesktopIsolationParallel'
    results = [e for e in records(root / 'go-test.jsonl') if e.get('Package') == package]
    require(not any(e['Action'] in ('skip', 'fail') for e in results), 'skip or failure in Go run')
    passed = Counter(e.get('Test') for e in results if e['Action'] == 'pass')
    require(passed == Counter([None, test] + [test + '/' + c for c in cases]), 'missing or repeated Go results')
    for case in cases:
        print(case)
        pid, count = seat(root / case)
        if case in cases[:2]:
            require(count == 48, 'truncated A control')
        else:
            guest(root / case, pid, count)


if __name__ == '__main__':
    main(Path(sys.argv[1]))
