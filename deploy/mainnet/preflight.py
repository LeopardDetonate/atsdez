#!/usr/bin/env python3
# free signals: https://194-242-56-10.sslip.io/m/gh
"""Craig-run inventory before sequential host reuse; never stops/starts services."""
import argparse
import datetime as dt
import json
import os
from pathlib import Path
import shutil
import subprocess

DOCKER = ['docker', '--host', 'unix:///var/run/docker.sock']
NAMES = ['constella-recovery-1-node-1', 'constella-recovery-1-explorer-1',
         'constella-recovery-1-postgres-1']
ROLES = ['node', 'explorer', 'postgres']
REPORT_FIELDS = ['Id', 'Name', 'Image', 'State', 'RestartCount', 'Mounts']

def run(argv):
    p = subprocess.run(argv, capture_output=True, text=True, timeout=30)
    if p.returncode:
        raise RuntimeError(f'{argv[:3]} failed: {p.stderr[-1500:]}')
    return p.stdout

def summarize(container):
    # Deliberately exclude Config.Env: it can contain database credentials.
    result = {k: container[k] for k in REPORT_FIELDS}
    labels = container['Config'].get('Labels', {})
    result['project'] = labels.get('com.docker.compose.project')
    result['service'] = labels.get('com.docker.compose.service')
    result['compose_files'] = labels.get('com.docker.compose.project.config_files')
    result['compose_working_directory'] = labels.get('com.docker.compose.project.working_dir')
    result['host'] = {k: container['HostConfig'][k] for k in
                      ['RestartPolicy', 'Memory', 'MemorySwap', 'NanoCpus', 'PortBindings']}
    result['networks'] = container['NetworkSettings']['Networks']
    return result

def validate(containers):
    if len(containers) != 3:
        raise ValueError('Expected exactly three recovery-testnet cloud services')
    for c, role in zip(containers, ROLES):
        labels = c['Config'].get('Labels', {})
        if labels.get('com.docker.compose.project') != 'constella-recovery-1' or labels.get('com.docker.compose.service') != role:
            raise ValueError('Unexpected project/service; inspect inventory before proceeding')
        if not c['State']['Running'] or c['State']['OOMKilled']:
            raise ValueError('Recovery-testnet service not running cleanly')
    mounts = [m for m in containers[0]['Mounts'] if m['Destination'] == '/data']
    if len(mounts) != 1 or mounts[0].get('Name') != 'constella-recovery-1-node-data':
        raise ValueError('Unexpected node data volume')
    env = dict(s.split('=', 1) for s in containers[0]['Config']['Env'] if '=' in s)
    if env.get('CONSTELLA_MINE') != '0':
        raise ValueError('Cloud node is not validation-only')
    if env.get('CONSTELLA_PORT') != '7044':
        raise ValueError('Cloud node is not the expected recovery-testnet listener')
    if containers[2]['HostConfig']['PortBindings']:
        raise ValueError('Postgres has published host ports')

def node_version(node):
    # November recovery image and December Observatory overlay respectively.
    path = node.get('Path')
    if path not in ('/constella', '/node'):
        raise ValueError('Unknown recovery node executable')
    version = run(DOCKER + ['exec', node['Id'], path, '--version']).strip()
    if not version.endswith(' protocol=5 network=testnet chain=743c9132822e62ea'):
        raise ValueError('Unexpected testnet network identity')
    return version

def collect():
    report = {'format': 1, 'started_at': dt.datetime.now(dt.timezone.utc).isoformat(),
              'service_mutations': False, 'cutover_authorized': False,
              'mainnet_approved': False}
    try:
        containers = json.loads(run(DOCKER+['inspect', *NAMES]))
        report['services'] = [summarize(c) for c in containers]
        validate(containers)
        info = json.loads(run(DOCKER+['info', '--format', '{{json .}}']))
        report['docker'] = {k: info.get(k) for k in
                            ['ServerVersion', 'NCPU', 'MemTotal', 'DockerRootDir', 'Architecture']}
        root = info['DockerRootDir']
        space = shutil.disk_usage(root)
        stat = os.statvfs(root)
        report['storage'] = {'path': root, 'total_bytes': space.total,
                             'used_bytes': space.used, 'free_bytes': space.free,
                             'total_inodes': stat.f_files, 'free_inodes': stat.f_favail}
        report['running_containers'] = [json.loads(line) for line in
            run(DOCKER+['ps', '--no-trunc', '--format',
                        '{"id":"{{.ID}}","name":"{{.Names}}","image":"{{.Image}}","status":"{{.Status}}"}']).splitlines()]
        report['testnet_node_version'] = node_version(containers[0])
        sql = "SELECT pg_database_size(current_database());"
        report['database_bytes'] = int(run(DOCKER+['exec', NAMES[2], 'psql', '-X',
            '-v', 'ON_ERROR_STOP=1', '-U', 'constella', '-d', 'explorer_recovery_1', '-Atc', sql]).strip())
        table_sql = "SELECT tablename FROM pg_tables WHERE schemaname='public' ORDER BY tablename;"
        report['database_tables'] = run(DOCKER+['exec', NAMES[2], 'psql', '-X',
            '-v', 'ON_ERROR_STOP=1', '-U', 'constella', '-d', 'explorer_recovery_1', '-Atc', table_sql]).splitlines()
        p = subprocess.run(['systemctl', 'list-timers', '--all', '--no-pager'],
                           capture_output=True, text=True, timeout=15)
        report['related_timers'] = [s for s in p.stdout.splitlines()
                                    if any(w in s.lower() for w in ['constella', 'catasterism'])]
        report['warnings'] = []
        timer = subprocess.run(['systemctl', 'is-active', 'constella-recovery-storage.timer'],
                               capture_output=True, text=True, timeout=15)
        report['storage_timer_active'] = timer.returncode == 0 and timer.stdout.strip() == 'active'
        if not report['storage_timer_active']:
            report['warnings'].append('Recovery storage timer unconfirmed. Verify disk monitoring and delivered alerts.')
        if space.free < 20*1024**3:
            report['warnings'].append('Less than20GiB free; resolve retained-archive/mainnet/WAL/restore headroom before cutover')
        if any(c['RestartCount'] for c in containers):
            report['warnings'].append('Recorded automatic restarts require explanation')
        report['passed'] = not report['warnings']
    except Exception as exc:
        report.update(passed=False, error=str(exc))
    report['finished_at'] = dt.datetime.now(dt.timezone.utc).isoformat()
    return report

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, required=True, help='new private report path; never overwritten')
    args = parser.parse_args()
    os.umask(0o077)
    if args.out.exists():
        parser.error('output exists; preserve it and choose a new report path')
    report = collect()
    with args.out.open('x', encoding='utf-8') as f:
        json.dump(report, f, indent=2)
        f.write('\n')
    print(json.dumps({'report': str(args.out), 'passed': report['passed'],
                      'warnings': report.get('warnings', []), 'error': report.get('error'),
                      'docker': report.get('docker'), 'storage': report.get('storage'),
                      'database_bytes': report.get('database_bytes'),
                      'testnet_node_version': report.get('testnet_node_version'),
                      'services': [{k: c[k] for k in ['Name', 'Id', 'Image', 'State', 'host',
                                                       'compose_files', 'compose_working_directory']}
                                   for c in report.get('services', [])],
                      'running_containers': report.get('running_containers'),
                      'related_timers': report.get('related_timers'),
                      'service_mutations': False, 'mainnet_approved': False}, indent=2))
    return 0 if report['passed'] else 1

if __name__ == '__main__':
    raise SystemExit(main())
