# Writes atomic_write_json.golden: Python's json.dumps(d, ensure_ascii=False,
# indent=2) + '\n' for the dict that TestAtomicWriteJSONMatchesPythonBytes
# builds in the same insertion order.
#   python3 -I atomic_write_json.py > atomic_write_json.golden
import json
import sys

d = {}
d['service'] = 'demo'
d['last_result'] = 'failure'
d['first_seen_at'] = '2026-01-01T00:00:00.123456+08:00'
d['last_duration_seconds'] = 12.0
d['floats'] = [1.0, 1e16, 1e-05, 0.0001, 1e15, 123456789.123, -0.0, 0.1 + 0.2, 5e-324,
               1.7976931348623157e308, float('nan'), float('inf'), float('-inf'), 2.5,
               100.0, 1e22, 1.5e-7, 0.5, 1234567890123456.7, 12345678901234567.0, 3.0e-5]
d['ints'] = [0, -1, 2**53 + 1, 9223372036854775807]
d['text'] = ('quote " backslash \\ nl \n cr \r tab \t bs \b ff \f nul \x00 us \x1f '
             'del \x7f é 中文     emoji \U0001f600 <>&\'')
d['empty_list'] = []
d['empty_obj'] = {}
d['nested'] = {'z': 1, 'a': [{'k': None, 'b': False}, [], [[]]], 'm': {}}
d['last_result'] = 'success'
d['tuple'] = (1, 'two')
del d['first_seen_at']
d['first_seen_at'] = 'later'
d['ключ'] = True

sys.stdout.buffer.write((json.dumps(d, ensure_ascii=False, indent=2) + '\n').encode())
