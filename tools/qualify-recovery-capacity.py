#!/usr/bin/env python3
"""Full-history recovery differential and combined 4-GiB/2-CPU capacity fixture.

All PostgreSQL/C/Go candidate processes share one constrained container. The
independent full-path Go reference runs separately and is not a production
memory measurement. Unique private network, no published ports or live peers.
"""
import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import shlex
import subprocess
import tarfile
import time
import uuid
import re
import copy

ROOT = Path(__file__).resolve().parents[1]


def digest(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--history', type=Path, required=True)
    parser.add_argument('--state', type=Path, required=True)
    parser.add_argument('--go-audit', type=Path, required=True)
    parser.add_argument('--c-audit', type=Path)
    parser.add_argument('--skip-c', action='store_true', help='C qualified separately, e.g. concurrent native ARM fixture')
    parser.add_argument('--baseline', type=Path, help='hash-bound full-path SQL reference already qualified independently')
    parser.add_argument('--ssh-host', help='explicit authorized homelab SSH destination; never production')
    parser.add_argument('--docker', default='docker')
    parser.add_argument('--context')
    parser.add_argument('--memory-mib', type=int, default=4096)
    parser.add_argument('--cpus', type=float, default=2)
    parser.add_argument('--preserve-failure', action='store_true', help='stop and retain the owned service fixture/volume on failure for investigation')
    parser.add_argument('--restore-dump', type=Path, help='restore a complete locally validated candidate schema instead of importing history')
    parser.add_argument('--node-archive', type=Path, help='stopped LMDB data tar captured by the native driver')
    parser.add_argument('--cache-evict', type=Path, help='fixture-only executable for cold file-cache tests')
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    if args.restore_dump and not args.baseline:parser.error('--restore-dump requires its independent SQL --baseline')
    args.out.mkdir(parents=True, exist_ok=False)
    images = json.loads((ROOT/'release/build-inputs.json').read_text())['images']
    token = 'constella-capacity-'+uuid.uuid4().hex[:10]
    parent, oracle = token+'-services', token+'-reference'
    schema, oracle_schema = 'replay_qa_'+uuid.uuid4().hex[:24], 'replay_qa_'+uuid.uuid4().hex[:24]
    created, network, jobs, opened = [], False, [], []
    expected = json.loads(args.state.read_text())
    report = {'status': 'running', 'history_sha256': digest(args.history), 'records': expected['known'],
              'services': parent, 'reference': oracle, 'network': token,
              'limits': {'combined_candidate_memory_bytes': args.memory_mib*1024**2, 'combined_candidate_cpus': args.cpus,
                         'reference_memory_bytes': 2*1024**3, 'reference_cpus': 1},
              'gates': {'restart_seconds': 60, 'query_p95_seconds': 2, 'oom': 0, 'node_rss_max_bytes': 512*1024**2,
                        'explorer_rss_max_bytes': 1536*1024**2, 'disk_envelope_bytes': 80*1024**3},
              'scope': 'complete captured history, not a two-year/account-growth or physical Lightsail IOPS guarantee', 'phases': {}}
    source_files = sorted(p for folder in ('src', 'explorer') for p in (ROOT/folder).rglob('*') if p.is_file() and
                          p.suffix in ('.c', '.h', '.inc', '.go', '.mod', '.sum'))
    report['source_sha256'] = {str(p.relative_to(ROOT)): digest(p) for p in source_files}
    report['audit_binaries'] = {str(p): digest(p) for p in (args.go_audit,args.c_audit) if p is not None}
    report['restore_inputs']={str(p):digest(p) for p in (args.restore_dump,args.node_archive,args.cache_evict) if p is not None}
    if not args.skip_c and args.c_audit is None:
        parser.error('--c-audit required unless --skip-c')
    docker_command=[args.docker]+(['--context',args.context] if args.context else [])
    ssh=['ssh','-o','BatchMode=yes','-o','ControlMaster=no','-o','ControlPath=none','-o','StrictHostKeyChecking=yes','-o','ConnectTimeout=8',args.ssh_host] if args.ssh_host else []

    def backend(command):
        return ssh+[shlex.join(docker_command+list(map(str,command)))] if ssh else docker_command+list(map(str,command))

    def save():
        (args.out/'results.json').write_text(json.dumps(report, indent=2)+'\n')

    def docker(*command, **kwargs):
        result = subprocess.run(backend(command), capture_output=True, timeout=180, **kwargs)
        if result.returncode:
            raise RuntimeError('Docker '+str(command[:3])+': '+result.stderr.decode(errors='replace'))
        return result

    def sql(statement, database='explorer'):
        return docker('exec', parent, 'psql', '-X', '-U', 'constella', '-d', database, '-v', 'ON_ERROR_STOP=1', '-Atc', statement).stdout.decode().strip()

    def wait_database():
        deadline=time.monotonic()+120
        while time.monotonic()<deadline:
            ready=subprocess.run(backend(['exec',parent,'pg_isready','-h','127.0.0.1','-U','constella','-d','explorer']),capture_output=True,timeout=10)
            if ready.returncode==0:return
            time.sleep(1)
        raise RuntimeError('capacity PostgreSQL not ready')

    def cp_bytes(target, files):
        payload = io.BytesIO()
        with tarfile.open(fileobj=payload, mode='w') as archive:
            for source, destination, executable in files:
                data = Path(source).read_bytes()
                member = tarfile.TarInfo(destination); member.size=len(data); member.mode=0o755 if executable else 0o600
                archive.addfile(member, io.BytesIO(data))
        docker('cp', '-', target+':/', input=payload.getvalue())

    def read_file(path):
        archive_bytes = docker('cp', parent+':'+path, '-').stdout
        with tarfile.open(fileobj=io.BytesIO(archive_bytes)) as archive:
            return archive.extractfile(archive.getmembers()[0]).read()

    def start(label, command):
        log = (args.out/(label+'.log')).open('wb'); opened.append(log)
        proc = subprocess.Popen(backend(command), stdout=log, stderr=subprocess.STDOUT)
        jobs.append(proc)
        return {'label': label, 'proc': proc, 'began': time.monotonic()}

    def wait(phases, expected_codes=None):
        expected_codes = expected_codes or {}
        remaining = list(phases)
        with (args.out/'resources.jsonl').open('a') as samples:
            while remaining:
                for phase in list(remaining):
                    code = phase['proc'].poll()
                    if code is None:
                        continue
                    elapsed = round(time.monotonic()-phase['began'], 3)
                    report['phases'][phase['label']] = {'exit': code, 'seconds': elapsed}
                    save()
                    if code != expected_codes.get(phase['label'], 0):
                        raise RuntimeError(phase['label']+' failed; inspect its log')
                    remaining.remove(phase)
                    print('END', phase['label'], code, elapsed, flush=True)
                sample = docker('stats', '--no-stream', '--format', '{{json .}}', *[parent]+([oracle] if oracle in created else [])).stdout.decode()
                memory = docker('exec', parent, 'sh', '-ec', 'cat /sys/fs/cgroup/memory.current /sys/fs/cgroup/memory.peak /sys/fs/cgroup/memory.events').stdout.decode()
                samples.write(json.dumps({'at': time.time(), 'stats': [json.loads(x) for x in sample.splitlines() if x], 'memory': memory})+'\n'); samples.flush()
                if remaining:
                    time.sleep(2 if len(remaining)==1 else 10)

    def go_phase(phase, label, database='explorer'):
        return start(label, ['exec', '-e', 'EXPLORER_TEST_DB=postgres://constella:disposable-recovery-test@127.0.0.1/'+database+'?sslmode=disable',
                    '-e', 'CONSTELLA_REPLAY_SCHEMA='+schema, '-e', 'CONSTELLA_RECOVERY_PHASE='+phase,
                    '-e', 'CONSTELLA_RECOVERY_REPORT=/qa/'+label+'.json', '-e', 'CONSTELLA_REPLAY_HISTORY=/qa/history',
                    '-e', 'CONSTELLA_REPLAY_C_STATE=/qa/state.json', '-e', 'CONSTELLA_REPLAY_SHA256='+report['history_sha256'],
                    '-e', 'CONSTELLA_REPLAY_BASELINE=/qa/oracle.json', '-e', 'CONSTELLA_REPLAY_BASELINE_SHA256='+report.get('oracle_report_sha256',''),
                    '-e', 'GOMEMLIMIT=1024MiB', '-e', 'GOMAXPROCS=1', parent, '/qa/go-audit',
                    '-test.run=^TestFullHistoryRecoveryAudit$', '-test.v', '-test.timeout=12h'])

    try:
        docker('network', 'create', '--internal', token); network=True
        docker('run', '-d', '--name', parent, '--network', token, '--cpus='+str(args.cpus), '--memory='+str(args.memory_mib)+'m', '--memory-swap='+str(args.memory_mib)+'m', '--pids-limit=256',
               '-e', 'POSTGRES_USER=constella', '-e', 'POSTGRES_PASSWORD=disposable-recovery-test', '-e', 'POSTGRES_DB=explorer',
               images['postgres']['ref'], 'postgres', '-c', 'max_connections=40', '-c', 'shared_buffers=64MB', '-c', 'max_wal_size=512MB')
        created.append(parent); save()
        wait_database()
        files=[(args.go_audit,'qa/go-audit',True),(args.history,'qa/history',False),(args.state,'qa/state.json',False)]
        if args.c_audit is not None:files.append((args.c_audit,'qa/c-audit',True))
        if args.cache_evict:files.append((args.cache_evict,'qa/cache-evict',True))
        cp_bytes(parent, files)
        docker('exec',parent,'mkdir','-p','/qa/c-data')
        if args.restore_dump:
            dump=args.restore_dump.read_bytes()
            listing=docker('exec','-i',parent,'pg_restore','--list',input=dump).stdout.decode()
            schemas=re.findall(r' SCHEMA - (replay_qa_[0-9a-f]{24}) ',listing)
            assert len(schemas)==1, 'backup must contain exactly one owned candidate schema'
            schema=schemas[0]
            job_log=(args.out/'initial-restore.log').open('wb'); opened.append(job_log)
            proc=subprocess.run(backend(['exec','-i',parent,'pg_restore','-U','constella','-d','explorer','--exit-on-error']),input=dump,stdout=job_log,stderr=subprocess.STDOUT,timeout=3600)
            assert proc.returncode==0,'complete snapshot restore failed'
        if args.node_archive:
            transformed=io.BytesIO()
            with tarfile.open(args.node_archive) as original,tarfile.open(fileobj=transformed,mode='w') as dest:
                for member in original:
                    name=member.name.rstrip('/')
                    assert name in {'data','data/state.lmdb','data/state.lmdb/data.mdb','data/state.lmdb/lock.mdb','data/state.lmdb/node.lock'}, 'unexpected node backup path'
                    if name.endswith(('/lock.mdb','/node.lock')):continue
                    assert member.isdir() or member.isfile(),'unexpected node backup object'
                    target=copy.copy(member); target.name='qa/c-data'+name[len('data'):]
                    target.uid=target.gid=0; target.uname=target.gname=''; target.pax_headers={}
                    dest.addfile(target,original.extractfile(member) if member.isfile() else None)
            docker('cp','-',parent+':/',input=transformed.getvalue())
        report['candidate_schema']=schema; report['oracle_schema']=oracle_schema; save()
        # Independent full-path reference has its own fixed budget and schema.
        reference_job=None
        if args.baseline is None:
            docker('create','--name',oracle,'--network',token,'--memory=2g','--memory-swap=2g','--cpus=1','--pids-limit=128',
               '--tmpfs','/reports:rw,size=32m,mode=1777','--cap-drop=ALL','--security-opt=no-new-privileges',
               '-e','GOMAXPROCS=1','-e','GOMEMLIMIT=1536MiB',
               '-e','EXPLORER_TEST_DB=postgres://constella:disposable-recovery-test@'+parent+'/explorer?sslmode=disable',
               '-e','CONSTELLA_REPLAY_SCHEMA='+oracle_schema,'-e','CONSTELLA_REPLAY_PHASE=oracle',
               '-e','CONSTELLA_REPLAY_HISTORY=/qa/history','-e','CONSTELLA_REPLAY_C_STATE=/qa/state.json',
               '-e','CONSTELLA_REPLAY_SHA256='+report['history_sha256'],'-e','CONSTELLA_REPLAY_REPORT=/reports/oracle.json',
               images['alpine_c_builder']['ref'],'/qa/go-audit','-test.run=^TestRealHistoryReplayAudit$','-test.v','-test.timeout=12h')
            created.append(oracle)
            cp_bytes(oracle,[(args.go_audit,'qa/go-audit',True),(args.history,'qa/history',False),(args.state,'qa/state.json',False)])
            reference_job=start('oracle',['start','-a',oracle])
        c_job=None
        if not args.skip_c and not args.node_archive:
            c_job=start('c-import',['exec','-e','CONSTELLA_AUDIT_LEDGER_THROUGH='+str(max(0,expected['known']-64)),parent,
                                    'sh','-ec','/qa/c-audit ingest /qa/c-data /qa/history > /qa/c-import.json'])
        go_job=go_phase('import','go-import') if not args.restore_dump else None
        print('START full-history independent reference and constrained C/Go services', token, flush=True)
        wait([job for job in (reference_job,c_job,go_job) if job is not None],{'c-import':73,'go-import':73})
        oracle_results=[json.loads(args.baseline.read_text())] if args.baseline else [json.loads(line.split('REPLAY_REPORT ',1)[1]) for line in (args.out/'oracle.log').read_text().splitlines() if 'REPLAY_REPORT ' in line]
        assert len(oracle_results)==1 and oracle_results[0]['state']==expected
        oracle_path=args.out/'oracle.json'; oracle_path.write_text(json.dumps(oracle_results[0],sort_keys=True)+'\n')
        report['oracle_report_sha256']=digest(oracle_path)
        cp_bytes(parent,[(oracle_path,'qa/oracle.json',False)])
        report['oracle']=oracle_results[0]
        sql('CREATE OR REPLACE FUNCTION '+schema+'.forbid_old_proofs() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION \'old proof replay forbidden\'; END $$; DROP TRIGGER IF EXISTS forbid_old_proofs ON '+schema+'.constella_verified; CREATE TRIGGER forbid_old_proofs BEFORE INSERT ON '+schema+'.constella_verified FOR EACH ROW EXECUTE FUNCTION '+schema+'.forbid_old_proofs()')
        for phase,label in [('resume','go-tail'),('compare','go-compare'),*[('resume','go-restart-'+str(i)) for i in range(1,6)],('queries','go-queries')]:
            job=go_phase(phase,label); wait([job])
            result=json.loads(read_file('/qa/'+label+'.json')); report[label]=result
            (args.out/(label+'.json')).write_text(json.dumps(result,indent=2)+'\n')
        for phase,label in [('resume','c-tail'),('oracle','c-oracle'),*[('resume','c-restart-'+str(i)) for i in range(1,6)]]:
            if args.skip_c:break
            if args.cache_evict and phase=='resume':
                report.setdefault('c_cache_evictions',[]).append(json.loads(docker('exec',parent,'/qa/cache-evict','/qa/c-data').stdout))
            job=start(label,['exec',parent,'sh','-ec','/qa/c-audit '+phase+' /qa/c-data > /qa/'+label+'.json']); wait([job])
            result=json.loads(read_file('/qa/'+label+'.json')); report[label]=result
            (args.out/(label+'.json')).write_text(json.dumps(result,indent=2)+'\n')
            assert result['state']==expected and result['proofs_validated']==result['records_read']==0
            if phase!='oracle':assert result['seconds']<=60
            assert result['max_rss_kib']*1024<=512*1024**2
        # A real database process/container restart empties shared buffers and
        # invalidates all backend sessions. Existing state must remain usable.
        docker('restart','--time=30',parent)
        wait_database()
        job=go_phase('resume','go-after-db-restart'); wait([job])
        report['go-after-db-restart']=json.loads(read_file('/qa/go-after-db-restart.json'))
        if args.cache_evict:
            uid=docker('exec',parent,'id','-u','postgres').stdout.decode().strip()
            docker('stop','--time=30',parent)
            evict_name=token+'-cache-evict'
            docker('create','--name',evict_name,'--network=none','--volumes-from',parent+':ro','--user',uid+':'+uid,
                   '--cap-drop=ALL','--security-opt=no-new-privileges','--memory=64m','--pids-limit=16',images['alpine_c_builder']['ref'],
                   '/cache-evict','/var/lib/postgresql/data')
            created.append(evict_name)
            cp_bytes(evict_name,[(args.cache_evict,'cache-evict',True)])
            report['pg_cache_eviction']=json.loads(docker('start','-a',evict_name).stdout)
            docker('rm',evict_name); created.remove(evict_name)
            docker('start',parent); wait_database()
            job=go_phase('resume','go-cold-cache'); wait([job])
            report['go-cold-cache']=json.loads(read_file('/qa/go-cold-cache.json'))
        backup=docker('exec',parent,'pg_dump','-U','constella','-d','explorer','-Fc','-n',schema).stdout
        backup_path=args.out/'fixture.dump'; backup_path.write_bytes(backup)
        docker('exec',parent,'createdb','-U','constella','restored')
        docker('exec','-i',parent,'pg_restore','-U','constella','-d','restored','--exit-on-error',input=backup)
        job=go_phase('compare','go-restored','restored'); wait([job])
        report['go-restored']=json.loads(read_file('/qa/go-restored.json'))
        report['disk']=docker('exec',parent,'du','-sk','/qa/c-data','/var/lib/postgresql/data').stdout.decode()
        report['database_size_bytes']=int(sql('SELECT pg_database_size(current_database())'))
        report['candidate_schema_bytes']=int(sql("SELECT coalesce(sum(pg_total_relation_size(c.oid)),0) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','m','p') AND n.nspname='"+schema+"'"))
        report['cgroup']=docker('exec',parent,'sh','-ec','cat /sys/fs/cgroup/memory.peak /sys/fs/cgroup/memory.events /sys/fs/cgroup/cpu.stat').stdout.decode()
        assert 'oom_kill 0' in report['cgroup']
        assert all(digest(ROOT/name)==value for name,value in report['source_sha256'].items()), 'source changed during full qualification'
        assert digest(args.history)==report['history_sha256']
        report['status']='passed'
    except BaseException as error:
        report['status']='failed'
        report['error']=str(error)
        raise
    finally:
        for name in reversed(created):
            try:
                if name==parent and report['status']!='passed' and args.preserve_failure:
                    docker('stop','--time=30',parent)
                    report['retained_stopped_fixture']=parent
                    continue
                state=json.loads(docker('inspect','--format','{{json .State}}',name).stdout)
                report.setdefault('container_states',{})[name]=state
                report.setdefault('cleanup',{})[name]=docker('rm','-fv',name).returncode
            except Exception as error:report.setdefault('cleanup',{})[name]=str(error)
        if network and not report.get('retained_stopped_fixture'):
            report.setdefault('cleanup',{})[token]=docker('network','rm',token).returncode
        for proc in jobs:
            if proc.poll() is None:
                proc.wait(timeout=30)
        for log in opened:log.close()
        save()
    print(json.dumps({'status':report['status'],'records':expected['known']}))


if __name__=='__main__':
    main()
