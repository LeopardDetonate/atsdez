#!/usr/bin/env python3
# 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
"""Local isolated economic workload against exact mainnet kit binaries.

Owns only unique containers/internal bridges and a new evidence directory.
No host ports, external peers, live funds, operator data or remote contexts.
"""
import argparse
import datetime
import hashlib
import json
import math
import os
from pathlib import Path
import shutil
import subprocess
import threading
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]
DOCKER = ['docker', '--host', 'unix:///var/run/docker.sock']
TABLES = ('shares', 'txs', 'claims', 'accounts', 'payouts', 'sci_payouts')


def digest(path):
    with path.open('rb') as f:
        return hashlib.file_digest(f, 'sha256').hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--kit', type=Path, required=True)
    parser.add_argument('--fixture', type=Path, required=True)
    parser.add_argument('--generator', type=Path, required=True)
    parser.add_argument('--oracle', type=Path, required=True)
    parser.add_argument('--node-audit', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--plumbing-only', action='store_true', help='debug the harness with an existing small fixture; never growth qualification')
    args = parser.parse_args()
    kit, fixture, generator, oracle = [p.resolve(strict=True) for p in (args.kit, args.fixture, args.generator, args.oracle)]
    audit = args.node_audit.resolve(strict=True)
    out = args.out.resolve(); out.mkdir(parents=True, exist_ok=False)
    prefix = 'constella-economic-qa-' + uuid.uuid4().hex[:10]
    node, web, db, sender = [prefix+'-'+s for s in ('node', 'explorer', 'db', 'sender')]
    p2p, private = prefix+'-p2p', prefix+'-database'
    created, networks = [], []
    monitoring_stop = threading.Event()
    monitor = None
    report = {'status': 'running', 'prefix': prefix, 'started_at': time.time(),
              'scope': 'real signed fanout/return transactions and mainnet proofs; local constrained staging, no cloud IOPS or long-term history claim',
              'gates': {'ready_seconds': 120, 'catchup_seconds': 180, 'restart_seconds': 60,
                        'query_p95_seconds': 2, 'query_p99_seconds': 2, 'oom_kills': 0},
              'inputs': {str(p): digest(p) for p in (fixture, generator, oracle, audit, kit/'bin/constella', kit/'bin/constella-explorer', kit/'bin/constella-recovery')},
              'limits': {'node_memory_mib': 512, 'node_cpus': .5, 'explorer_memory_mib': 1536,
                         'explorer_cpus': .5, 'postgres_memory_mib': 384, 'postgres_cpus': .25}, 'phases': {}}
    report['plumbing_only'] = args.plumbing_only
    if args.plumbing_only:
        report['scope'] = 'harness plumbing only; no economic or growth qualification'
    report['source_sha256'] = {str(p.relative_to(ROOT)): digest(p) for p in sorted((ROOT/'src').rglob('*'))
                               if p.is_file() and p.suffix in ('.c', '.h', '.inc')}
    report['source_sha256'].update({name: digest(ROOT/name) for name in
                                    ('tests/economic_fixture.c', 'tests/replay_audit.c', 'tests/recovery_audit.c', 'tools/qualify-economic-growth.py')})

    def save():
        (out/'results.json').write_text(json.dumps(report, indent=2)+'\n')

    def docker(*command, input=None, timeout=120):
        r = subprocess.run(DOCKER+list(map(str, command)), input=input, capture_output=True, timeout=timeout)
        if r.returncode:
            raise RuntimeError(str(command[:4])+': '+r.stderr.decode(errors='replace'))
        return r.stdout

    def sql(statement, database='explorer'):
        return docker('exec', db, 'psql', '-X', '-U', 'constella', '-d', database,
                      '-v', 'ON_ERROR_STOP=1', '-Atc', statement).decode().strip()

    def create(name, *command):
        docker('create', '--name', name, *command); created.append(name)

    def phase(label, command, timeout=180):
        began = time.monotonic()
        with (out/(label+'.log')).open('wb') as log:
            r = subprocess.run(command, stdout=log, stderr=subprocess.STDOUT, timeout=timeout)
        report['phases'][label] = {'seconds': round(time.monotonic()-began, 4), 'exit': r.returncode}; save()
        r.check_returncode()
        print(label, report['phases'][label], flush=True)

    def database_ready():
        end = time.monotonic()+120
        while time.monotonic() < end:
            r = subprocess.run(DOCKER+['exec', db, 'pg_isready', '-h', '127.0.0.1', '-U', 'constella', '-d', 'explorer'], capture_output=True, timeout=5)
            if r.returncode == 0:
                return
            time.sleep(.5)
        raise RuntimeError('database startup timeout')

    def fetch(path):
        return docker('exec', db, 'wget', '-q', '-T', '5', '-O', '-', 'http://'+web+':3071'+path, timeout=10)

    def ready(label, expected, maximum):
        began = time.monotonic(); end = began+maximum; since = int(time.time())
        while time.monotonic() < end:
            try:
                data = json.loads(fetch('/api/stats')); meta = data['meta']
                # The Explorer deliberately samples at most 64 accounts per
                # health cycle. Full correctness is checked separately below.
                checked_at = datetime.datetime.fromisoformat(meta.get('check_at', '').replace('Z', '+00:00')).timestamp()
                if (meta.get('tip') == expected['tip'] and meta.get('check') in ('ok', 'sample')
                        and meta.get('peer') == 'true' and checked_at >= since
                        and meta.get('check_height') == str(expected['height'])):
                    assert meta['chain_id'] == 'c3a06d881699acdf'
                    report['phases'][label] = {'seconds': round(time.monotonic()-began, 4), 'stats': data}; save()
                    return data
            except (RuntimeError, ValueError, KeyError):
                pass
            time.sleep(.5)
        raise RuntimeError(label+' catchup/ledger agreement timeout')

    def fingerprint(database='explorer'):
        # Hash ordered rows on the workstation, including all fields. No
        # single aggregate string is allocated in PostgreSQL.
        result = {}
        for table in TABLES:
            raw = sql('SELECT row_to_json(t)::text FROM "'+table+'" t ORDER BY row_to_json(t)::text COLLATE "C"', database).encode()
            result[table] = {'rows': int(sql('SELECT count(*) FROM '+table, database)), 'sha256': hashlib.sha256(raw).hexdigest()}
        return result

    def compare(expected, database='explorer'):
        rows = sql("SELECT encode(addr,'hex'),balance::text,nonce::text,shares FROM accounts ORDER BY addr", database)
        accounts = [{'addr': a, 'balance': int(b), 'nonce': int(n), 'shares': int(s)}
                    for a,b,n,s in (row.split('|') for row in rows.splitlines())]
        assert accounts == expected['accounts'], 'every-account differential mismatch'
        meta = dict(row.split('|', 1) for row in sql('SELECT key,value FROM meta', database).splitlines())
        for key in ('tip', 'height', 'escrow', 'blocks', 'txs', 'sci_paid', 'sci_claims'):
            assert str(expected[key]) == meta[key], (key, meta.get(key), expected[key])
        assert int(sql("SELECT count(*) FROM txs WHERE status='applied'", database)) == expected['txs']
        assert int(sql("SELECT count(*) FROM txs WHERE status<>'applied'", database)) == 0
        assert sum(a['balance'] for a in accounts)+expected['escrow'] == expected['blocks']*50*100000000
        if not args.plumbing_only:
            wanted_raw, wanted_tx = {}, {}
            with fixture.open('rb') as stream:
                while length := stream.read(2):
                    raw = stream.read(int.from_bytes(length, 'little'))
                    share = hashlib.blake2b(raw[:124], digest_size=32).hexdigest()
                    wanted_raw[share] = raw.hex()
                    for i in range(int.from_bytes(raw[124:126], 'little')):
                        tx = raw[126+i*152:126+(i+1)*152]
                        uid = share+bytes([i]).hex()
                        fields = [uid, hashlib.blake2b(tx, digest_size=32).hexdigest(), share, str(i),
                                  tx[:32].hex(), tx[32:64].hex(),
                                  *[str(int.from_bytes(tx[j:j+8], 'little')) for j in (64, 72, 80)], 'applied']
                        wanted_tx[uid] = '|'.join(fields)
            stored_raw = dict(row.split('|') for row in sql("SELECT encode(id,'hex'),encode(raw,'hex') FROM shares", database).splitlines())
            assert stored_raw == wanted_raw, 'raw share storage differs from framed input'
            stored_tx = sql("SELECT encode(uid,'hex'),encode(id,'hex'),encode(share_id,'hex'),idx,encode(from_addr,'hex'),encode(to_addr,'hex'),amount,fee,nonce,status FROM txs ORDER BY uid", database).splitlines()
            assert stored_tx == [wanted_tx[uid] for uid in sorted(wanted_tx)], 'independent transaction-row comparison failed'
        return {'accounts': len(accounts), 'applied_transactions': expected['txs'], 'full_accounts_and_totals_equal': True,
                'raw_shares_and_transactions_equal': not args.plumbing_only}

    def check_fixture_clock():
        timestamps = []
        with fixture.open('rb') as stream:
            while header := stream.read(2):
                assert len(header) == 2, 'truncated fixture length'
                n = int.from_bytes(header, 'little'); raw = stream.read(n)
                assert len(raw) == n and n >= 128, 'truncated fixture payload'
                timestamps.append(int.from_bytes(raw[40:48], 'little'))
        assert timestamps
        now = int(time.time())
        report['fixture_clock'] = {'at': now, 'oldest': min(timestamps), 'newest': max(timestamps),
                                   'accelerated_burst': True, 'sustained_arrival_rate_qualified': False}
        if not args.plumbing_only:
            assert max(timestamps) >= now-600, 'history is too old for live gossip; regenerate timestamped proofs'
            assert max(timestamps) <= now+7200, 'fixture exceeds mainnet future-time rule'

    def resources(label):
        data = {}
        for name in (node, web, db):
            data[name] = json.loads(docker('inspect', name))[0]['State']
            data[name]['memory_peak_bytes'] = int(docker('exec', name, 'cat', '/sys/fs/cgroup/memory.peak'))
            data[name]['memory_events'] = docker('exec', name, 'cat', '/sys/fs/cgroup/memory.events').decode()
            data[name]['cpu_stat'] = docker('exec', name, 'cat', '/sys/fs/cgroup/cpu.stat').decode()
            assert not data[name]['OOMKilled'] and 'oom_kill 0' in data[name]['memory_events']
        data['database_bytes'] = int(sql('SELECT pg_database_size(current_database())'))
        data['relations_bytes'] = int(sql("SELECT coalesce(sum(pg_total_relation_size(oid)),0) FROM pg_class WHERE relnamespace='public'::regnamespace AND relkind='r'"))
        data['wal_bytes_generated'] = int(sql("SELECT pg_wal_lsn_diff(pg_current_wal_lsn(),'0/0')::numeric"))
        data['pg_disk'] = docker('exec', db, 'du', '-sk', '/var/lib/postgresql/data').decode()
        data['node_disk_bytes'] = sum(p.stat().st_blocks*512 for p in (out/'node-data').rglob('*') if p.is_file())
        report.setdefault('resources', {})[label] = data; save()

    try:
        save()
        check_fixture_clock()
        phase('verify-kit', ['python3', str(kit/'node-kit.py'), 'verify'])
        # Independent legacy full-path C oracle, including every balance/nonce.
        reference = out/'reference'; reference.mkdir()
        (reference/'shares.mainnet-v5').write_bytes(fixture.read_bytes())
        phase('full-replay-oracle', [str(oracle), str(reference)])
        expected = json.loads((out/'full-replay-oracle.log').read_text().splitlines()[-1]); report['expected'] = expected
        if not args.plumbing_only:
            assert expected['txs'] >= 32 and len(expected['accounts']) >= 17 and expected['blocks'] > 0
        for network in (p2p, private):
            docker('network', 'create', '--internal', network); networks.append(network)
        postgres = json.loads((ROOT/'release/build-inputs.json').read_text())['images']['postgres']['ref']
        alpine = json.loads((ROOT/'release/build-inputs.json').read_text())['images']['alpine_c_builder']['ref']
        create(db, '--network', private, '--memory=384m', '--memory-swap=384m', '--cpus=.25', '--pids-limit=128',
               '-e', 'POSTGRES_USER=constella', '-e', 'POSTGRES_PASSWORD=disposable-qa', '-e', 'POSTGRES_DB=explorer',
               postgres, 'postgres', '-c', 'shared_buffers=64MB', '-c', 'max_connections=40')
        docker('start', db); database_ready()
        data = out/'node-data'; data.mkdir()
        common = ['--read-only', '--cap-drop=ALL', '--security-opt=no-new-privileges', '--pids-limit=128',
                  '--tmpfs', '/tmp:rw,noexec,nosuid,size=16m', '-v', str(kit/'bin')+':/kit:ro']
        create(node, *common, '--user', str(os.getuid())+':'+str(os.getgid()), '--network', p2p, '--memory=512m', '--memory-swap=512m', '--cpus=.5',
               '-v', str(data)+':/data', '-e', 'CONSTELLA_DATA=/data', '-e', 'CONSTELLA_MINE=0', '-e', 'CONSTELLA_DUTY=0',
               '-e', 'CONSTELLA_PORT=7045', '-e', 'CONSTELLA_PRIVATE_NET=1', '-e', 'CONSTELLA_PEERS='+sender+':1',
               alpine, '/kit/constella')
        docker('start', node)
        node_ip = json.loads(docker('inspect', node))[0]['NetworkSettings']['Networks'][p2p]['IPAddress']
        create(web, *common, '--network', p2p, '--memory=1536m', '--memory-swap=1536m', '--cpus=.5',
               '-e', 'GOMAXPROCS=1', '-e', 'GOMEMLIMIT=1152MiB', '-e', 'EXPLORER_HTTP=:3071',
               '-e', 'EXPLORER_NODE='+node+':7045',
               '-e', 'EXPLORER_DB=postgres://constella:disposable-qa@'+db+'/explorer?sslmode=disable', alpine, '/kit/constella-explorer')
        docker('network', 'connect', private, web); docker('start', web)
        create(sender, '--network', p2p, '--read-only', '--cap-drop=ALL', '--security-opt=no-new-privileges',
               '--memory=256m', '--memory-swap=256m', '--cpus=1', '--pids-limit=32',
               '-v', str(generator)+':/fixture:ro', '-v', str(fixture)+':/history:ro',
               alpine, '/fixture', 'push', node_ip+':7045', '/history')
        # Give the serving path time to initialize before feeding the fixture.
        deadline = time.monotonic()+120
        while time.monotonic() < deadline:
            try:
                if json.loads(fetch('/api/stats')).get('meta', {}).get('peer') == 'true':
                    break
            except (RuntimeError, ValueError):
                pass
            time.sleep(.5)
        else:
            raise RuntimeError('initial peer startup timeout')
        resources('empty')
        under_load = []
        def probe_during_ingestion():
            while not monitoring_stop.is_set():
                began = time.monotonic()
                try:
                    data = json.loads(fetch('/api/stats'))
                    under_load.append({'seconds': time.monotonic()-began, 'height': data.get('meta', {}).get('height')})
                except Exception as error:
                    under_load.append({'error': repr(error), 'seconds': time.monotonic()-began})
                monitoring_stop.wait(.25)
        monitor = threading.Thread(target=probe_during_ingestion); monitor.start()
        phase('network-ingestion', DOCKER+['start', '-a', sender], timeout=1800)
        if args.plumbing_only:
            # Historical fixture timestamps deliberately suppress live gossip.
            # Reconnect to exercise requested history synchronization instead.
            docker('restart', '--time=30', web)
        ready('indexed', expected, 180)
        monitoring_stop.set(); monitor.join(timeout=20)
        report['queries_during_ingestion'] = under_load
        assert under_load
        if not args.plumbing_only:
            assert not any('error' in s for s in under_load), 'API failure during economic ingestion'
        load_times = sorted(s['seconds'] for s in under_load if 'error' not in s)
        assert load_times
        report['queries_under_load_p95_seconds'] = load_times[math.ceil(.95*len(load_times))-1]
        report['queries_under_load_p99_seconds'] = load_times[math.ceil(.99*len(load_times))-1]
        if not args.plumbing_only:
            assert report['queries_under_load_p99_seconds'] <= 2, 'economic-ingestion API p99 exceeds budget'
        report['comparison'] = compare(expected)
        resources('loaded')
        samples = []
        addresses = expected['accounts']
        for i in range(100):
            path = ['/api/stats', '/api/blocks', '/api/address/'+addresses[(i*97)%len(addresses)]['addr'], '/api/share/'+expected['tip']][i%4]
            began = time.monotonic(); json.loads(fetch(path)); samples.append(time.monotonic()-began)
        samples.sort()
        report['queries'] = {'samples': len(samples), 'p95_seconds': samples[math.ceil(.95*len(samples))-1],
                             'p99_seconds': samples[math.ceil(.99*len(samples))-1], 'includes_docker_exec_overhead': True}
        assert report['queries']['p95_seconds'] <= 2 and report['queries']['p99_seconds'] <= 2
        before = fingerprint(); report['table_fingerprints'] = before
        sql("CREATE FUNCTION forbid_old_proofs() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'unexpected old proof replay'; END $$; CREATE TRIGGER forbid_old_proofs BEFORE INSERT ON constella_verified FOR EACH ROW EXECUTE FUNCTION forbid_old_proofs()")
        docker('kill', '--signal=KILL', web); docker('start', web)
        ready('after-process-loss', expected, 60); compare(expected); assert fingerprint() == before
        docker('restart', '--time=30', db); database_ready()
        # A lost exclusive writer session intentionally terminates Explorer.
        docker('stop', '--time=30', web); docker('start', web)
        ready('after-db-restart', expected, 60); compare(expected); assert fingerprint() == before
        docker('restart', '--time=60', node)
        ready('after-node-restart', expected, 60)
        resources('after-recovery')
        docker('stop', '--time=30', web)
        backup = docker('exec', db, 'pg_dump', '-U', 'constella', '-d', 'explorer', '-Fc')
        (out/'explorer.dump').write_bytes(backup); report['dump_bytes'] = len(backup)
        docker('exec', db, 'createdb', '-U', 'constella', 'restored')
        docker('exec', '-i', db, 'pg_restore', '-U', 'constella', '-d', 'restored', '--exit-on-error', input=backup)
        compare(expected, 'restored'); assert fingerprint('restored') == before
        report['backup_restore_equal'] = True
        # Exact offline recovery tool exports the stopped node's persisted raw
        # history. A full replay must independently reproduce all account state.
        docker('stop', '--time=60', node)
        phase('durable-node-state', [str(audit), 'resume', str(data)])
        assert json.loads((out/'durable-node-state.log').read_text().splitlines()[-1])['state'] == expected
        report['durable_node_all_accounts_equal'] = True
        restored_node = out/'restored-node-data'
        shutil.copytree(data, restored_node)
        phase('restored-node-state', [str(audit), 'resume', str(restored_node)])
        restored = json.loads((out/'restored-node-state.log').read_text().splitlines()[-1])
        assert restored['state'] == expected and restored['proofs_validated'] == 0
        report['node_backup_restore_equal'] = True
        phase('persisted-node-export', [str(kit/'bin/constella-recovery'), 'export', str(data), str(out/'persisted.history')])
        assert digest(out/'persisted.history') == digest(fixture)
        report['persisted_node_history_equal'] = True
        assert all(digest(Path(p)) == sha for p,sha in report['inputs'].items())
        assert all(digest(ROOT/p) == sha for p,sha in report['source_sha256'].items())
        report['status'] = 'passed'
    except BaseException as error:
        report['status'] = 'failed'; report['error'] = repr(error); raise
    finally:
        monitoring_stop.set()
        if monitor is not None:
            monitor.join(timeout=20)
        for name in reversed(created):
            try:
                logs = subprocess.run(DOCKER+['logs', name], capture_output=True, timeout=30)
                (out/(name+'.log')).write_bytes(logs.stdout+logs.stderr)
                report.setdefault('final_states', {})[name] = json.loads(docker('inspect', name))[0]['State']
                docker('rm', '-fv', name); report.setdefault('cleanup', {})[name] = 0
            except Exception as error:
                report.setdefault('cleanup', {})[name] = repr(error)
        for name in reversed(networks):
            try:
                docker('network', 'rm', name); report.setdefault('cleanup', {})[name] = 0
            except Exception as error:
                report.setdefault('cleanup', {})[name] = repr(error)
        if any(value != 0 for value in report.get('cleanup', {}).values()):
            report['status'] = 'failed'
            report['cleanup_error'] = 'one or more owned fixture resources could not be removed'
        report['ended_at'] = time.time(); save()
    if report['status'] != 'passed':
        raise RuntimeError('qualification failed; inspect '+str(out/'results.json'))
    print(json.dumps({'status': report['status'], 'report': str(out/'results.json')}))


if __name__ == '__main__':
    main()
