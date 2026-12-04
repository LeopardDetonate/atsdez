#!/usr/bin/env python3
# 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
"""Run the exact cloud profile on unique local fixture storage, then remove it."""
import argparse
import json
from pathlib import Path
import secrets
import socket
import subprocess
import time
import urllib.error
import urllib.request
import uuid

ROOT = Path(__file__).resolve().parents[2]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--node-image', required=True)
    parser.add_argument('--explorer-image', required=True)
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=False)
    out = args.out.resolve()
    prefix = 'constella-launch-smoke-' + uuid.uuid4().hex[:10]
    report = {'status': 'running', 'project': prefix, 'scope': 'local exact cloud service profile, unique volumes/network', 'checks': []}
    for port in (7044, 3072):
        with socket.socket() as test:
            test.bind(('127.0.0.1', port))
    env = out / 'runtime.env'
    env.write_text(f'NODE_IMAGE={args.node_image}\nEXPLORER_IMAGE={args.explorer_image}\nPOSTGRES_IMAGE=postgres:16-alpine@sha256:f4610795587492cd4fb887c2dc3de301b813278bb6f616992061141b5f15ac36\nRECOVERY_DB_PASSWORD={secrets.token_hex(32)}\nP2P_BIND=127.0.0.1\nNODE_ADVERTISE=\nNODE_PEERS=\n')
    env.chmod(0o600)
    override = out / 'volumes.json'
    override.write_text(json.dumps({'volumes': {name: {'name': prefix + '-' + name} for name in ('node-data', 'pgdata')}}))
    command = ['docker', 'compose', '--env-file', str(env), '-p', prefix, '-f', str(ROOT / 'deploy/testnet-recovery-1/compose.yml'), '-f', str(override)]

    def compose(*args):
        return subprocess.run(command + list(args), capture_output=True, check=True, timeout=120)

    def ready(label):
        began = time.monotonic()
        for _ in range(300):
            try:
                with urllib.request.urlopen('http://127.0.0.1:3072/api/stats', timeout=2) as response:
                    meta = json.load(response)['meta']
                network = json.loads((ROOT / 'release/testnet-recovery-1.json').read_text())
                assert meta['chain_id'] == network['chain_id'] and meta['height'] == '0'
                assert meta['tip'] == network['genesis_id']
                report['checks'].append({'phase': label, 'ready_seconds': time.monotonic() - began, 'meta': meta})
                return
            except (OSError, urllib.error.HTTPError):
                time.sleep(.1)
        raise RuntimeError(label + ' did not serve new genesis')

    try:
        config = json.loads(compose('config', '--format', 'json').stdout)
        assert all(v['name'].startswith(prefix + '-') for v in config['volumes'].values())
        assert config['services']['node']['environment']['CONSTELLA_MINE'] == '0'
        assert not config['services']['postgres'].get('ports')
        assert config['networks']['database']['internal']
        compose('up', '-d', '--no-build', '--pull', 'never')
        ready('fresh-genesis')
        compose('restart')
        ready('compose-restart')
        compose('restart', 'postgres')
        ready('postgres-restart')
        # Wait for the old writer to exit/restart, rather than accepting one last old response.
        time.sleep(3)
        ready('writer-reconnected')
        ids = compose('ps', '-q').stdout.decode().split()
        states = json.loads(subprocess.check_output(['docker', 'inspect', *ids]))
        assert len(states) == 3 and all(c['State']['Running'] and not c['State']['OOMKilled'] for c in states)
        report['containers'] = [{'name': c['Name'], 'image': c['Image'], 'oom': c['State']['OOMKilled'],
                                 'memory_limit': c['HostConfig']['Memory'], 'nano_cpus': c['HostConfig']['NanoCpus']} for c in states]
        report['status'] = 'passed'
    finally:
        (out / 'services.log').write_bytes(compose('logs', '--no-color').stdout)
        compose('down', '-v', '--remove-orphans')
        env.unlink()
        (out / 'result.json').write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps({'status': report['status'], 'out': str(out)}, indent=2))


if __name__ == '__main__':
    main()
