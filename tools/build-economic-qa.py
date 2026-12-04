#!/usr/bin/env python3
# 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
"""Build local economic qualification helpers into a new evidence directory."""
import argparse
import hashlib
import json
from pathlib import Path
import shlex
import subprocess

ROOT = Path(__file__).resolve().parents[1]


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--cc', default='cc')
    args = parser.parse_args()
    out = args.out.resolve(); out.mkdir(parents=True, exist_ok=False)
    core = (ROOT/'Makefile').read_text().split('CORE := ', 1)[1].split('\nAPP ', 1)[0].replace('\\\n', ' ').split()
    recovery = ['src/recovery.c', 'src/vendor/lmdb/mdb.c', 'src/vendor/lmdb/midl.c']
    report = {'status': 'running', 'commands': [], 'binaries': {}, 'source_sha256': {}}
    for p in sorted((ROOT/'src').rglob('*')):
        if p.is_file() and p.suffix in ('.c', '.h', '.inc'):
            report['source_sha256'][str(p.relative_to(ROOT))] = digest(p)
    for name in ('Makefile', 'tests/economic_fixture.c', 'tests/replay_audit.c', 'tests/recovery_audit.c'):
        report['source_sha256'][name] = digest(ROOT/name)
    try:
        for name, source, durable in [('economic-fixture', 'tests/economic_fixture.c', False),
                                      ('replay-audit', 'tests/replay_audit.c', False),
                                      ('recovery-audit', 'tests/recovery_audit.c', True)]:
            inputs = [p for p in core if not (durable and p == 'src/chain.c')]
            command = shlex.split(args.cc)+['-std=c11', '-O2', '-D_GNU_SOURCE', '-DCONSTELLA_NETWORK=4',
                                           '-pthread', '-Isrc', '-static', '-Wall', '-Wextra']
            if durable:
                command += ['-DCONSTELLA_RECOVERY=1']
                inputs += recovery
            command += ['-o', str(out/name), *inputs, source, '-lm']
            report['commands'].append(command)
            with (out/(name+'-build.log')).open('wb') as log:
                r = subprocess.run(command, cwd=ROOT, stdout=log, stderr=subprocess.STDOUT, timeout=180)
            r.check_returncode()
            report['binaries'][name] = digest(out/name)
            print('built', name, flush=True)
        assert all(digest(ROOT/name) == sha for name,sha in report['source_sha256'].items()), 'source changed while building'
        report['status'] = 'passed'
    except BaseException as error:
        report['status'] = 'failed'; report['error'] = repr(error); raise
    finally:
        (out/'build.json').write_text(json.dumps(report, indent=2)+'\n')


if __name__ == '__main__':
    main()
