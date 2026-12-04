#!/usr/bin/env python3
# 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
"""Build and test the native mainnet wallet with disposable loopback fixtures."""
import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess

ROOT = Path(__file__).resolve().parents[1]


def sha(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--rustc', type=Path, required=True)
    args = parser.parse_args()
    args.out = args.out.resolve()
    args.out.mkdir(parents=True, exist_ok=False)
    report = {'status': 'running', 'started_at': dt.datetime.now(dt.timezone.utc).isoformat(),
              'architecture': platform.machine(), 'scope': 'native local wallet; no live keys, transfers or peers', 'phases': {}}
    env = dict(os.environ, RUSTC=str(args.rustc.resolve()), CARGO_TARGET_DIR=str(ROOT / 'wallet/target-mainnet'))
    cargo = ['cargo', '--offline']

    def save():
        (args.out / 'result.json').write_text(json.dumps(report, indent=2) + '\n')

    def phase(name, command, extra=None, expected=0):
        print('START', name, flush=True)
        with (args.out / (name + '.log')).open('w') as stream:
            result = subprocess.run([str(a) for a in command], cwd=ROOT, env=dict(env, **(extra or {})),
                                    stdout=stream, stderr=subprocess.STDOUT, timeout=900)
        report['phases'][name] = {'exit': result.returncode, 'expected': expected}
        save()
        if (result.returncode == 0) != (expected == 0):
            raise RuntimeError(name + ' unexpected exit; inspect retained log')
        print('END', name, flush=True)

    try:
        files = [ROOT / 'Makefile', ROOT / 'wallet/Cargo.toml', ROOT / 'wallet/Cargo.lock', ROOT / 'wallet/build.rs', ROOT / 'wallet/backend.c']
        files += [p for directory in ['wallet/src', 'src'] for p in (ROOT / directory).rglob('*') if p.is_file()]
        report['source_sha256'] = {str(p.relative_to(ROOT)): sha(p) for p in files}
        report['rustc'] = subprocess.check_output([args.rustc, '--version'], text=True).strip()
        phase('format', ['cargo', 'fmt', '--manifest-path', 'wallet/Cargo.toml', '--check'])
        for label, features in [('historical-testnet', []), ('recovery-testnet', ['--features', 'recovery-testnet']), ('mainnet', ['--features', 'mainnet'])]:
            phase('unit-' + label, cargo + ['test', '--manifest-path', 'wallet/Cargo.toml', '--locked', *features])
        phase('mutually-exclusive-profiles', cargo + ['check', '--manifest-path', 'wallet/Cargo.toml', '--locked', '--features', 'mainnet,recovery-testnet'], expected=1)
        # The system clippy-driver embeds its own compiler. Keep its cache
        # separate from the pinned release rustc/std to avoid mixed metadata.
        phase('clippy', cargo + ['clippy', '--manifest-path', 'wallet/Cargo.toml', '--locked', '--features', 'mainnet', '--all-targets', '--', '-D', 'warnings'],
              {'RUSTC': os.environ.get('CONSTELLA_CLIPPY_RUSTC', shutil.which('rustc') or 'rustc'),
               'CARGO_TARGET_DIR': str(ROOT / 'wallet/target-mainnet/clippy-system')})
        target = 'aarch64-unknown-linux-musl' if platform.machine() == 'aarch64' else 'x86_64-unknown-linux-musl'
        phase('static-mainnet-wallet', ['make', 'mainnet-wallet', 'WALLET_RUSTC=' + str(args.rustc.resolve()), 'WALLET_TARGET=' + target], {'CARGO_NET_OFFLINE': 'true'})
        binary = ROOT / 'wallet/target-mainnet' / target / 'release/constella-wallet'
        core = (ROOT / 'Makefile').read_text().split('CORE := ', 1)[1].split('\nAPP ', 1)[0].replace('\\\n', ' ').split()
        peer = args.out / 'peer-mainnet'
        phase('build-peer', ['cc', '-std=c11', '-O2', '-D_GNU_SOURCE', '-DCONSTELLA_NETWORK=4', '-pthread', '-Isrc', '-o', peer, *core, 'wallet/tests/peer.c', '-lm'])
        phase('real-core-lost-ack-and-blank-restore', cargo + ['test', '--manifest-path', 'wallet/Cargo.toml', '--locked', '--features', 'mainnet', 'real_core_lost_ack', '--', '--ignored'],
              {'CONSTELLA_WALLET_TEST_BINARY': str(binary), 'CONSTELLA_WALLET_TEST_CORE': str(ROOT / 'wallet/tests/embedded-core'), 'CONSTELLA_WALLET_TEST_PEER': str(peer)})
        profile = json.loads(subprocess.check_output([binary, '--profile'], text=True))
        embedded = json.loads(subprocess.check_output([binary, '--wallet-core', 'profile'], text=True))
        if profile['chain_id'] != embedded['chain_id'] or profile['chain_id'] != 'c3a06d881699acdf' or embedded['network'] != 'mainnet-v5':
            raise RuntimeError('Rust/C mainnet identity differs')
        if profile['default_peer'] or profile['default_explorer']:
            raise RuntimeError('mainnet must not fall back to testnet endpoints')
        if any(sha(ROOT / name) != value for name, value in report['source_sha256'].items()):
            raise RuntimeError('source changed during qualification; repeat on frozen inputs')
        report.update(status='passed', binary={'sha256': sha(binary), 'path': str(binary), 'bytes': binary.stat().st_size}, profile=profile)
    except BaseException as error:
        report.update(status='failed', error=str(error))
        raise
    finally:
        report['finished_at'] = dt.datetime.now(dt.timezone.utc).isoformat()
        save()


if __name__ == '__main__':
    main()
