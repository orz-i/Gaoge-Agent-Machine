"""Replay IME and strict guest evidence offline. Needs only Python 3."""

from collections import Counter
from pathlib import Path
import sys

# Also work under python3 -I. Use the checked-in verifier, not the report dir.
sys.path.insert(0, str(Path(__file__).resolve().parent))
from verify import guest, records, require


def composition(events, letters):
    require(sorted(e['kind'] for e in events) == ['lookup', 'pinyin', 'preedit'],
            f'missing composition signals for {letters}')
    signals = {e['kind']: e for e in events}
    actual = ''.join(signals['pinyin']['text'].rstrip('|').split())
    require(actual == letters or (letters, actual) == ('zhon', 'zhong'),
            f'expected {letters} but saw {actual}')
    table = signals['lookup']
    words = table['candidates']
    require(table['cursor'] == 0 and len(words) >= 2 and all(words) and words[0] != words[1]
            and words[0] == signals['preedit']['text'], f'candidate and GTK preedit for {letters}')
    return words[0]


def check_line(row, number, codes, cancel):
    events = row['events']
    times = [e['at'] for e in events]
    require(times and times == sorted(times) and row['start'] <= times[0] <= times[-1] < row['end'],
            f'event order at {number}')
    keys = list(f'{number:05d}zhongwen')
    if cancel:
        keys += ['Escape', *'zhongwen']
    keys += ['space', 'Return']
    offsets = [i for i, e in enumerate(events) if e['kind'] == 'press'] + [len(events)]
    require(offsets[0] == 0 and len(offsets) == len(keys) + 1, f'key count at {number}')
    letters = candidate = ''
    for key, begin, end in zip(keys, offsets, offsets[1:]):
        edges = events[begin:begin+2]
        require(codes[key] > 0 and [(e['kind'], e['text'], e.get('code')) for e in edges] ==
                [('press', key, codes[key]), ('release', key, codes[key])], f'XI2 {key} at {number}')
        effect = events[begin+2:end]
        if key in 'zhongwen':
            letters += key
            candidate = composition(effect, letters)
            continue
        if key in ('Escape', 'space'):
            require(letters == 'zhongwen' and candidate == '中文', f'wrong selection at {number}')
            expected = [] if key == 'Escape' else [('commit', candidate), ('insert', candidate)]
            expected.append(('preedit', ''))
            letters = candidate = ''
        elif key == 'Return':
            expected = [('insert', '\n')]
        else:
            expected = [('commit', key), ('insert', key)]
        require([(e['kind'], e['text']) for e in effect] == expected, f'IME after {key} at {number}')


def seat(path):
    first, *rounds, last = records(path / 'ime.jsonl')
    require(first['engine'] == 'libpinyin' and first['pid'] > 1 and first['focus'] > 0 and
            all(name in first['versions'] for name in ('ibus\t', 'ibus-libpinyin', 'ibus-gtk3', 'libgtk-3-0')),
            'missing IME or Xvfb identity')
    require(rounds and all(row['magenta'] == 256 for row in [first, *rounds, last]), 'A marker')
    previous = 0
    for number, row in enumerate(rounds, 1):
        require(previous < row['start'] < row['end'], f'overlapping A lines at {number}')
        previous = row['end']
        check_line(row, number, first['codes'], path.name == 'cancel_retype' and number == 6)
    want = ''.join(f'{n:05d}中文\n' for n in range(1, len(rounds)+1))
    require(last['editor'] == want and last['events'] == [], 'GTK text or pending events')
    print(f'{path.name}: A {len(rounds)} numbered GTK lines, {len(want.encode())} bytes')
    return first['pid'], len(rounds)


def main(root):
    cases = ['baseline', 'cancel_retype', 'gam.fixture.editor', 'org.python.idle']
    package = 'github.com/orz-i/Gaoge-Agent-Machine/machine'
    test = 'TestDockerDesktopIsolationIME'
    results = [e for e in records(root / 'go-test.jsonl') if e.get('Package') == package]
    require(not any(e['Action'] in ('skip', 'fail') for e in results), 'skip or failure in Go run')
    passed = Counter(e.get('Test') for e in results if e['Action'] == 'pass')
    require(passed == Counter([None, test] + [test + '/' + c for c in cases]), 'missing or repeated Go results')
    for case in cases:
        pid, count = seat(root / case)
        if case in cases[:2]:
            require(count == 16, 'truncated A control')
        else:
            guest(root / case, pid, count)


if __name__ == '__main__':
    main(Path(sys.argv[1]))
