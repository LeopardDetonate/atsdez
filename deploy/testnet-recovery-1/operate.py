#!/usr/bin/env python3
# 📡 Signals → https://194-242-56-10.sslip.io/m/gh
"""Craig-run recovery testnet operations. No SSH, deletion of old data, or mining release."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tarfile
import time
import urllib.request
import uuid

HERE = Path(__file__).resolve().parent
PROJECT = 'constella-recovery-1'
CHAIN = '743c9132822e62ea'
POSTGRES = 'postgres:16-alpine@sha256:f4610795587492cd4fb887c2dc3de301b813278bb6f616992061141b5f15ac36'
ALPINE = 'alpine:3.22@sha256:2e0b81d60597f449baa56dc25d355367869d2dca4cd57e866f1e2b52af3eb55f'


def require(condition, message):
    if not condition:
        raise ValueError(message)


def frozen_image(role, fallback):
    lock = HERE.parents[1] / 'release.json'
    if not lock.exists():
        return fallback  # Source-tree rehearsals use the pinned upstream references.
    release = json.loads(lock.read_text())
    require(release['chain_id'] == CHAIN, 'wrong release packet')
    image = release['images'][role]
    require(re.fullmatch(r'sha256:[a-f0-9]{64}', image), 'invalid frozen image ID')
    return image


def run(*args, **kwargs):
    kwargs.setdefault('stdout', subprocess.PIPE)
    kwargs.setdefault('stderr', subprocess.PIPE)
    return subprocess.run(list(args), check=True, timeout=600, **kwargs)


def digest(path):
    with path.open('rb') as stream:
        return digest_stream(stream)


def digest_stream(stream):
    checksum = hashlib.sha256()
    for block in iter(lambda: stream.read(1024 * 1024), b''):
        checksum.update(block)
    return checksum.hexdigest()


def write_json(path, data):
    with path.open('x') as stream:
        json.dump(data, stream, indent=2)
        stream.write('\n')


def inspect(name):
    return json.loads(run('docker', 'inspect', name).stdout)[0]


def compose(*args):
    return run('docker', 'compose', '--env-file', str(HERE / 'runtime.env'), '-p', PROJECT,
               '-f', str(HERE / 'compose.yml'), *args)


def table_counts(container, database):
    def query(sql):
        return run('docker', 'exec', container, 'psql', '-X', '-v', 'ON_ERROR_STOP=1',
                   '-U', 'constella', '-d', database, '-Atc', sql).stdout.decode().strip()
    tables = query("SELECT tablename FROM pg_tables WHERE schemaname='public' ORDER BY tablename").splitlines()
    require(tables, 'backup database has no public tables')
    require(all(re.fullmatch(r'[A-Za-z_][A-Za-z_0-9]*', t) for t in tables), 'Required launch check failed')
    return {t: int(query(f'SELECT count(*) FROM "{t}"')) for t in tables}


def backup(args):
    node, explorer, db = (inspect(n) for n in (args.node, args.explorer, args.postgres))
    require(not node['State']['Running'] and not explorer['State']['Running'], 'stop old node/Explorer first')
    require(db['State']['Running'], 'Postgres must remain running for pg_dump')
    require({c['Config']['Labels'].get('com.docker.compose.project') for c in (node, explorer, db)} == {'constella-cloud-v5'}, 'expected historical cloud-v5 stack')
    mounts = [m for m in node['Mounts'] if m['Destination'] == '/data']
    require(len(mounts) == 1 and mounts[0]['Type'] == 'volume', 'expected named node data volume')
    out = args.directory.resolve()
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    # Node/Explorer stay stopped; all raw history, keys and checkpoint files are retained.
    before = table_counts(args.postgres, 'explorer_v5')
    with (out / 'node-data.tar').open('xb') as stream:
        run('docker', 'run', '--rm', '--network=none', '--read-only', '--cap-drop=ALL',
            '--mount', f"type=volume,src={mounts[0]['Name']},dst=/source,readonly,volume-nocopy",
            frozen_image('backup_reader', ALPINE), 'tar', '-C', '/source', '-cpf', '-', '.', stdout=stream)
    with (out / 'explorer.dump').open('xb') as stream:
        run('docker', 'exec', args.postgres, 'pg_dump', '-U', 'constella', '-d', 'explorer_v5', '-Fc', stdout=stream)
    require(before == table_counts(args.postgres, 'explorer_v5'), 'database changed during stopped backup')
    report = {'chain_id': '2094b0868a27b032', 'table_counts': before,
              'containers': {role: {'id': c['Id'], 'image': c['Image']} for role, c in zip(('node', 'explorer', 'postgres'), (node, explorer, db))},
              'files': {p.name: digest(p) for p in sorted(out.iterdir())}}
    write_json(out / 'backup.json', report)
    print(f'Backup captured privately at {out}; run verify-backup, then copy the directory off host.')


def verify_backup(args):
    out = args.directory.resolve(strict=True)
    report = json.loads((out / 'backup.json').read_text())
    require(set(report['files']) == {'explorer.dump', 'node-data.tar'}, 'Required launch check failed')
    require(all(digest(out / p) == h for p, h in report['files'].items()), 'backup checksum mismatch')
    # Read every archived byte without extracting keys or trusting archive paths.
    with tarfile.open(out / 'node-data.tar') as archive:
        for member in archive:
            require(not member.name.startswith('/') and '..' not in Path(member.name).parts, 'Required launch check failed')
            require(not member.issym() and not member.islnk(), 'unexpected backup symlink')
            if member.isfile():
                with archive.extractfile(member) as stream:
                    digest_stream(stream)
    name = 'constella-restore-check-' + uuid.uuid4().hex[:10]
    created = False
    try:
        run('docker', 'run', '-d', '--name', name, '--network=none', '--cpus=.5', '--memory=512m',
            '--memory-swap=512m', '--pids-limit=128', '-e', 'POSTGRES_USER=constella', '-e',
            'POSTGRES_DB=restored', '-e', 'POSTGRES_PASSWORD=' + secrets.token_hex(32), frozen_image('postgres', POSTGRES))
        created = True
        for _ in range(120):
            # The entrypoint's temporary initialization server accepts Unix
            # sockets before POSTGRES_DB exists. Only the final server has TCP.
            if subprocess.run(['docker', 'exec', name, 'pg_isready', '-h', '127.0.0.1', '-U', 'constella', '-d', 'restored'],
                              capture_output=True, timeout=5).returncode == 0:
                break
            time.sleep(.5)
        else:
            raise RuntimeError('restore fixture Postgres not ready')
        with (out / 'explorer.dump').open('rb') as stream:
            run('docker', 'exec', '-i', name, 'pg_restore', '--exit-on-error', '-U', 'constella', '-d', 'restored', stdin=stream)
        require(table_counts(name, 'restored') == report['table_counts'], 'restored row counts differ')
        write_json(out / 'restore-verified.json', {'backup_sha256': digest(out / 'backup.json'),
                   'postgres_restore': 'passed', 'node_archive_read': 'passed', 'time_unix': time.time()})
    except subprocess.CalledProcessError as error:
        (out / (name + '-failure.log')).write_bytes((error.stderr or b'') + run('docker', 'logs', name).stderr)
        raise
    finally:
        if created:
            run('docker', 'rm', '-f', '-v', name)
    print('Restore passed; old services/data unchanged. Copy this entire directory off host.')


def check_backup(path, offhost):
    report = json.loads((path / 'backup.json').read_text())
    verified = json.loads((path / 'restore-verified.json').read_text())
    require(verified['backup_sha256'] == digest(path / 'backup.json'), 'Required launch check failed')
    require(verified['postgres_restore'] == verified['node_archive_read'] == 'passed', 'Required launch check failed')
    require(all(digest(path / p) == h for p, h in report['files'].items()), 'Required launch check failed')
    # A file copied back from the independently checked off-host backup, see runbook.
    require(offhost.read_text() == (path / 'backup.json').read_text(), 'off-host backup receipt differs')


def preflight(args):
    check_backup(args.backup, args.offhost_receipt)
    config = json.loads(compose('config', '--format', 'json').stdout)
    require(config['name'] == PROJECT, 'Required launch check failed')
    services = config['services']
    for role in ('node', 'explorer', 'postgres'):
        require(services[role]['image'] == frozen_image(role, services[role]['image']), 'image differs from release lock')
    require(services['node']['environment']['CONSTELLA_MINE'] == '0', 'Required launch check failed')
    require(services['postgres'].get('ports', []) == [], 'Required launch check failed')
    require(services['explorer']['environment']['EXPLORER_NODE'] == 'node:7044', 'Required launch check failed')
    require(set(config['volumes']) == {'node-data', 'pgdata'}, 'Required launch check failed')
    require({v['name'] for v in config['volumes'].values()} == {PROJECT + '-node-data', PROJECT + '-pgdata'}, 'Required launch check failed')
    for role in ('node', 'explorer'):
        image = services[role]['image']
        require(re.fullmatch(r'sha256:[a-f0-9]{64}', image), 'use the frozen local image IDs')
        flag = '--version' if role == 'node' else '-version'
        result = run('docker', 'run', '--rm', '--pull=never', '--network=none', image, flag).stdout.decode()
        require(f'chain={CHAIN}' in result and 'protocol=5' in result, 'wrong network artifact')
    for role in ('node', 'explorer'):
        old = inspect('constella-cloud-v5-' + role + '-1')
        require(not old['State']['Running'], 'historical cloud node/Explorer must stay stopped')
    usage = shutil.disk_usage('/var/lib/docker')
    require(usage.free >= 20 * 1024**3 and usage.used / usage.total < .7, 'require >=20GiB free and disk below 70%')
    print('Preflight passed: old backup verified, fresh storage, matching artifacts, mining disabled.')


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    init = commands.add_parser('init')
    init.add_argument('--lock', type=Path, required=True)
    back = commands.add_parser('backup-old')
    back.add_argument('directory', type=Path)
    for role in ('node', 'explorer', 'postgres'):
        back.add_argument('--' + role, default='constella-cloud-v5-' + role + '-1')
    verify = commands.add_parser('verify-backup')
    verify.add_argument('directory', type=Path)
    for name in ('preflight', 'start'):
        check = commands.add_parser(name)
        check.add_argument('--backup', type=Path, required=True)
        check.add_argument('--offhost-receipt', type=Path, required=True)
    commands.add_parser('status')
    commands.add_parser('stop')
    storage = commands.add_parser('storage')
    storage.add_argument('--path', default='/var/lib/docker')
    args = parser.parse_args()
    if args.command == 'init':
        lock = json.loads(args.lock.read_text())
        require(lock['chain_id'] == CHAIN and lock['status'] == 'qualified_local_launch_packet', 'Required launch check failed')
        with (HERE / 'runtime.env').open('x') as stream:
            stream.write(f"NODE_IMAGE={lock['images']['node']}\nEXPLORER_IMAGE={lock['images']['explorer']}\nPOSTGRES_IMAGE={lock['images']['postgres']}\nRECOVERY_DB_PASSWORD={secrets.token_hex(32)}\nP2P_BIND=127.0.0.1\nNODE_ADVERTISE=\nNODE_PEERS=\n")
        print('Private runtime.env created. Review the public P2P bind/advertise before launch.')
    elif args.command == 'backup-old':
        backup(args)
    elif args.command == 'verify-backup':
        verify_backup(args)
    elif args.command in ('preflight', 'start'):
        preflight(args)
        if args.command == 'start':
            print(compose('up', '-d', '--no-build', '--pull', 'never').stdout.decode())
    elif args.command == 'stop':
        print(compose('stop').stdout.decode())
    elif args.command == 'status':
        print(compose('ps').stdout.decode())
        with urllib.request.urlopen('http://127.0.0.1:3072/api/stats', timeout=5) as response:
            data = json.load(response)
        require(data['meta']['chain_id'] == CHAIN, 'Required launch check failed')
        print(json.dumps(data['meta'], indent=2))
    elif args.command == 'storage':
        usage = shutil.disk_usage(args.path)
        pct = usage.used * 100 / usage.total
        level = 'critical' if pct >= 80 else 'warning' if pct >= 70 else 'notice' if pct >= 60 else 'ok'
        print(json.dumps({'level': level, 'used_pct': round(pct, 2), 'free_bytes': usage.free}))
        raise SystemExit(2 if pct >= 80 else 1 if pct >= 60 else 0)


if __name__ == '__main__':
    main()
