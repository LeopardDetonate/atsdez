#!/usr/bin/env python3
# 📡 Signals → https://194-242-56-10.sslip.io/m/gh
"""Explicit disposable PostgreSQL restart/backup qualification; no live peers.

Requires a locally built v5 Explorer. Owns only its unique container/anonymous
volume and the caller's new evidence directory. Never uses an operator DB.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import time
import urllib.error
import urllib.request
import uuid

ROOT = Path(__file__).resolve().parents[1]
DOCKER = ['docker', '--host', 'unix:///var/run/docker.sock']


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--explorer', type=Path, required=True)
    parser.add_argument('--fixture', type=Path, default=ROOT / 'tests/fixtures/sync-fork.testnet-v5')
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--expected-chain', default='2094b0868a27b032')
    args = parser.parse_args()
    binary = args.explorer.resolve(strict=True)
    args.out.mkdir(parents=True, exist_ok=False)
    name = 'constella-recovery-lifecycle-' + uuid.uuid4().hex[:10]
    image = json.loads((ROOT / 'release/build-inputs.json').read_text())['images']['postgres']['ref']
    processes, logs, created = [], [], False
    results = {'scope': '29 real public proof records; local process/database restart and backup restore; not scale/native-ARM qualification',
               'fixture': name, 'checks': []}
    results['binary_sha256'] = hashlib.sha256(binary.read_bytes()).hexdigest()
    results['fixture_sha256'] = hashlib.sha256(args.fixture.read_bytes()).hexdigest()

    def docker(*command, **kwargs):
        return subprocess.run([*DOCKER, *command], check=True, capture_output=True, timeout=60, **kwargs)

    def sql(statement, database='recovery'):
        return docker('exec', name, 'psql', '-X', '-v', 'ON_ERROR_STOP=1', '-U', 'constella', '-d', database,
                      '-Atc', statement).stdout.decode().strip()

    def wait_database():
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline:
            ready = subprocess.run([*DOCKER, 'exec', name, 'pg_isready', '-h', '127.0.0.1', '-U', 'constella', '-d', 'recovery'],
                                   capture_output=True, timeout=5)
            if ready.returncode == 0:
                return
            time.sleep(.1)
        raise RuntimeError('disposable PostgreSQL did not become ready')

    def dsn(database):
        return f'postgres://constella:disposable-recovery-test@{ip}:5432/{database}?sslmode=disable'

    def start(label, database='recovery'):
        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            port = sock.getsockname()[1]
        log = (args.out / (label + '.log')).open('w')
        logs.append(log)
        env = {key: value for key, value in os.environ.items() if not key.startswith(('EXPLORER_', 'CONSTELLA_'))}
        env.update(EXPLORER_DB=dsn(database), EXPLORER_NODE='127.0.0.1:1', EXPLORER_HTTP=f'127.0.0.1:{port}')
        proc = subprocess.Popen([str(binary)], env=env, stdout=log, stderr=log)
        processes.append(proc)
        began = time.monotonic()
        for _ in range(200):
            if proc.poll() is not None:
                raise RuntimeError(label + ' exited: ' + (args.out / (label + '.log')).read_text())
            try:
                with urllib.request.urlopen(f'http://127.0.0.1:{port}/api/stats', timeout=2) as response:
                    data = json.load(response)
                if data.get('meta', {}).get('height') == '28':
                    assert data['meta']['chain_id'] == args.expected_chain
                    results['checks'].append({'phase': label, 'ready_seconds': round(time.monotonic() - began, 3),
                                              'tip': data['meta']['tip'], 'height': data['meta']['height']})
                    return proc, data
            except (OSError, urllib.error.HTTPError):
                pass
            time.sleep(.05)
        raise RuntimeError(label + ' never served recovered state')

    def fingerprints(database='recovery'):
        # The fixed 29-record fixture is small; this full ordered-row aggregate
        # is an equality test, not a streaming large-production backup recipe.
        return {table: sql('SELECT count(*)::text || \':\' || md5(COALESCE(string_agg(row_to_json(t)::text, E\'\\n\' ORDER BY row_to_json(t)::text COLLATE "C"), \'\')) FROM "' + table + '" t', database)
                for table in ('shares', 'txs', 'claims', 'accounts', 'payouts', 'sci_payouts')}

    try:
        docker('run', '-d', '--name', name, '--cpus=.5', '--memory=512m', '--memory-swap=512m', '--pids-limit=128',
               '-e', 'POSTGRES_USER=constella', '-e', 'POSTGRES_PASSWORD=disposable-recovery-test',
               '-e', 'POSTGRES_DB=recovery', image)
        created = True
        wait_database()
        networks = json.loads(docker('inspect', name).stdout)[0]['NetworkSettings']['Networks']
        ip = next(value['IPAddress'] for value in networks.values() if value.get('IPAddress'))
        env = dict(os.environ, EXPLORER_DB=dsn('recovery'))
        imported = subprocess.run([str(binary), '-reindex-from', str(args.fixture.resolve(strict=True))],
                                  env=env, capture_output=True, timeout=30)
        (args.out / 'import.log').write_bytes(imported.stdout + imported.stderr)
        imported.check_returncode()
        # Successful restarts must not reconstruct the verified index.
        sql("CREATE FUNCTION forbid_old_proof_inserts() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'unexpected old proof replay'; END $$; "
            "CREATE TRIGGER forbid_old_proof_inserts BEFORE INSERT ON constella_verified FOR EACH ROW EXECUTE FUNCTION forbid_old_proof_inserts()")
        before = sql("SELECT json_agg(a ORDER BY addr) FROM accounts a")
        before_tables = fingerprints()
        proc, first = start('initial')
        proc.send_signal(signal.SIGKILL)
        assert proc.wait(timeout=10) == -signal.SIGKILL
        proc, resumed = start('after-process-loss')
        assert resumed['meta']['tip'] == first['meta']['tip']
        docker('restart', '--time=10', name)
        assert proc.wait(timeout=15) != 0  # Lost writer session requires a new process.
        wait_database()
        proc, recovered = start('after-database-restart')
        assert recovered['meta']['tip'] == first['meta']['tip']
        assert sql("SELECT json_agg(a ORDER BY addr) FROM accounts a") == before
        assert fingerprints() == before_tables
        proc.terminate()
        assert proc.wait(timeout=10) == 0
        backup = docker('exec', name, 'pg_dump', '-U', 'constella', '-d', 'recovery', '-Fc').stdout
        (args.out / 'fixture.dump').write_bytes(backup)
        docker('exec', name, 'createdb', '-U', 'constella', 'restored')
        docker('exec', '-i', name, 'pg_restore', '-U', 'constella', '-d', 'restored', '--exit-on-error', input=backup)
        proc, restored = start('after-backup-restore', 'restored')
        assert restored['meta']['tip'] == first['meta']['tip']
        assert sql("SELECT json_agg(a ORDER BY addr) FROM accounts a", 'restored') == before
        assert fingerprints('restored') == before_tables
        results['table_fingerprints'] = before_tables
        proc.terminate()
        assert proc.wait(timeout=10) == 0
        for label in ('initial', 'after-process-loss', 'after-database-restart', 'after-backup-restore'):
            assert 'validated 0 outstanding records' in (args.out / (label + '.log')).read_text()
        results['status'] = 'passed'
    finally:
        for proc in processes:
            if proc.poll() is None:
                proc.terminate()
                proc.wait(timeout=10)
        for log in logs:
            log.close()
        if created:
            (args.out / 'postgres.log').write_bytes(docker('logs', name).stdout + docker('logs', name).stderr)
            (args.out / 'postgres-state.json').write_bytes(docker('inspect', '--format', '{{json .State}}', name).stdout)
            docker('rm', '-f', '-v', name)
        (args.out / 'results.json').write_text(json.dumps(results, indent=2) + '\n')
    print(json.dumps(results, indent=2))


if __name__ == '__main__':
    main()
