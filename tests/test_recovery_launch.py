#!/usr/bin/env python3
# 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
"""Rehearse retired-chain backup/restore using unique local Docker fixtures only."""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--old-explorer', type=Path, required=True)
    parser.add_argument('--node-image', required=True)
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=False)
    spec = importlib.util.spec_from_file_location('recovery_operate', ROOT / 'deploy/testnet-recovery-1/operate.py')
    op = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(op)
    prefix = 'constella-launch-rehearsal-' + uuid.uuid4().hex[:10]
    names, volume = [], prefix + '-data'
    report = {'scope': 'unique local fixtures, no live peers/production', 'status': 'running'}

    def docker(*args, **kwargs):
        return subprocess.run(['docker', *args], check=True, capture_output=True, timeout=90, **kwargs)

    try:
        docker('volume', 'create', volume)
        node, explorer, postgres = [prefix + '-' + role for role in ('node', 'explorer', 'postgres')]
        for role, name in [('node', node), ('explorer', explorer)]:
            command = ['create', '--name', name, '--label', 'com.docker.compose.project=constella-cloud-v5']
            if role == 'node':
                command += ['--mount', f'type=volume,src={volume},dst=/data']
            docker(*command, args.node_image)
            names.append(name)
        docker('cp', str(ROOT / 'tests/fixtures/sync-fork.testnet-v5'), node + ':/data/shares.testnet-v5')
        docker('run', '-d', '--name', postgres, '--cpus=.5', '--memory=512m', '--memory-swap=512m',
               '--label', 'com.docker.compose.project=constella-cloud-v5', '-e', 'POSTGRES_USER=constella',
               '-e', 'POSTGRES_DB=explorer_v5', '-e', 'POSTGRES_PASSWORD=disposable-launch-fixture', op.POSTGRES)
        names.append(postgres)
        for _ in range(300):
            if subprocess.run(['docker', 'exec', postgres, 'pg_isready', '-h', '127.0.0.1', '-U', 'constella', '-d', 'explorer_v5'], capture_output=True).returncode == 0:
                break
            time.sleep(.2)
        else:
            raise RuntimeError('fixture Postgres not ready')
        config = op.inspect(postgres)
        ip = next(v['IPAddress'] for v in config['NetworkSettings']['Networks'].values() if v.get('IPAddress'))
        env = {k: v for k, v in os.environ.items() if not k.startswith(('CONSTELLA_', 'EXPLORER_'))}
        env['EXPLORER_DB'] = f'postgres://constella:disposable-launch-fixture@{ip}:5432/explorer_v5?sslmode=disable'
        imported = subprocess.run([str(args.old_explorer.resolve()), '-reindex-from', str(ROOT / 'tests/fixtures/sync-fork.testnet-v5')], env=env, capture_output=True, timeout=60)
        (args.out / 'old-import.log').write_bytes(imported.stdout + imported.stderr)
        imported.check_returncode()
        with tempfile.TemporaryDirectory(prefix='constella-backup-rehearsal-') as directory:
            backup = Path(directory) / 'backup'
            op.backup(argparse.Namespace(node=node, explorer=explorer, postgres=postgres, directory=backup))
            original = op.table_counts(postgres, 'explorer_v5')
            op.verify_backup(argparse.Namespace(directory=backup))
            receipt = Path(directory) / 'offhost.json'
            receipt.write_bytes((backup / 'backup.json').read_bytes())
            op.check_backup(backup, receipt)
            assert op.table_counts(postgres, 'explorer_v5') == original
            assert not op.inspect(node)['State']['Running'] and not op.inspect(explorer)['State']['Running']
            # A changed dump and a mismatched off-host receipt must both block start.
            dump = backup / 'explorer.dump'
            with dump.open('ab') as stream:
                stream.write(b'tamper')
            try:
                op.check_backup(backup, receipt)
            except ValueError:
                pass
            else:
                raise AssertionError('tampered backup accepted')
            with dump.open('r+b') as stream:
                stream.truncate(dump.stat().st_size - 6)
            receipt.write_text('{}')
            try:
                op.check_backup(backup, receipt)
            except ValueError:
                pass
            else:
                raise AssertionError('mismatched receipt accepted')
            report.update(status='passed', table_counts=original,
                          checks=['real legacy SQL import', 'full named-volume capture', 'isolated SQL restore and every table count',
                                  'node archive full read', 'old data unchanged/stopped', 'tamper refusal'])
    finally:
        if 'postgres' in locals() and postgres in names:
            (args.out / 'postgres.log').write_bytes(docker('logs', postgres).stdout + docker('logs', postgres).stderr)
        for name in reversed(names):
            docker('rm', '-f', '-v', name)
        docker('volume', 'rm', volume)
        (args.out / 'result.json').write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps(report, indent=2))


if __name__ == '__main__':
    main()
