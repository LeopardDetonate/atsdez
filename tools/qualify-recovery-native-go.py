#!/usr/bin/env python3
# 📡 Signals → https://194-242-56-10.sslip.io/m/gh
"""Build and SQL/race-test Go recovery natively on an authorized ARM homelab.

Produces the native manual-audit executable for qualify-recovery-capacity.py.
Only unique disposable containers/networks are created; no live service changes.
"""
import argparse
import hashlib
import io
import json
from pathlib import Path
import shlex
import subprocess
import tarfile
import time
import uuid

ROOT=Path(__file__).resolve().parents[1]


def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--host',required=True)
    p.add_argument('--out',type=Path,required=True)
    args=p.parse_args(); args.out.mkdir(parents=True,exist_ok=False)
    ssh=['ssh','-o','BatchMode=yes','-o','ControlMaster=no','-o','ControlPath=none','-o','StrictHostKeyChecking=yes','-o','ConnectTimeout=8',args.host]
    d=['/run/current-system/sw/bin/docker','--context','colima-constella-gate']
    token='constella-arm-go-'+uuid.uuid4().hex[:10]; db=token+'-db'; builder=token+'-build'
    created=[]; network=False
    report={'status':'running','fixture':token,'limits':{'builder_memory_mib':896,'builder_cpus':.5,'postgres_memory_mib':320,'postgres_cpus':.25}}
    def remote(command,**kw):
        return subprocess.run(ssh+[shlex.join(command)],check=True,capture_output=True,timeout=180,**kw)
    def save():
        (args.out/'results.json').write_text(json.dumps(report,indent=2)+'\n')
    try:
        arch=remote(d+['info','--format','{{.Architecture}}']).stdout.decode().strip()
        assert arch in ('aarch64','arm64'); report['architecture']=arch
        tracked=subprocess.check_output(['git','ls-files','--','explorer','src','tests/fixtures'],cwd=ROOT,text=True).splitlines()
        tracked+=list(str(path.relative_to(ROOT)) for path in (ROOT/'explorer').rglob('*.go'))
        files=sorted(set(tracked))
        assert not any(Path(name).name in ('AGENTS.md','CLAUDE.md') for name in files)
        report['source_sha256']={name:hashlib.sha256((ROOT/name).read_bytes()).hexdigest() for name in files}
        payload=io.BytesIO()
        def owned(member):
            member.uid=member.gid=0; member.uname=member.gname=''; return member
        with tarfile.open(fileobj=payload,mode='w') as archive:
            for name in files:archive.add(ROOT/name,arcname='work/'+name,filter=owned)
        (args.out/'source.tar').write_bytes(payload.getvalue())
        images=json.loads((ROOT/'release/build-inputs.json').read_text())['images']
        remote(d+['network','create','--internal',token]); network=True
        remote(d+['run','-d','--name',db,'--network',token,'--memory=320m','--memory-swap=320m','--cpus=.25','--pids-limit=128',
                  '-e','POSTGRES_USER=constella','-e','POSTGRES_PASSWORD=disposable-recovery-test','-e','POSTGRES_DB=explorer',images['postgres']['ref'],
                  'postgres','-c','max_connections=40','-c','shared_buffers=64MB']); created.append(db)
        for _ in range(120):
            result=subprocess.run(ssh+[shlex.join(d+['exec',db,'pg_isready','-U','constella','-d','explorer'])],capture_output=True,timeout=10)
            if not result.returncode:break
            time.sleep(1)
        else:raise RuntimeError('native PostgreSQL not ready')
        command='''set -eu
apk add --no-cache build-base
test "$(uname -m)" = aarch64
uname -sm
go version
mkdir /audit
cd /work/explorer
go vet -mod=vendor -tags protocolv5 ./...
go test -mod=vendor -race -tags protocolv5 ./... -count=1 -timeout=30m
CGO_ENABLED=0 go test -mod=vendor -tags protocolv5 -c -o /audit/recovery-audit.test ./internal/indexer
sha256sum /audit/recovery-audit.test
'''
        remote(d+['create','--name',builder,'--memory=896m','--memory-swap=896m','--cpus=.5','--pids-limit=128',
                  '--cap-drop=ALL','--security-opt=no-new-privileges','-e','GOMAXPROCS=1','-e','GOMEMLIMIT=640MiB','-e','CONSTELLA_CI=1',
                  '-e','EXPLORER_TEST_DB=postgres://constella:disposable-recovery-test@'+db+'/explorer?sslmode=disable',images['golang']['ref'],'sh','-ec',command]); created.append(builder)
        remote(d+['network','connect',token,builder])
        remote(d+['cp','-',builder+':/'],input=payload.getvalue()); save()
        print('START native ARM Go SQL/race',token,flush=True)
        began=time.monotonic()
        with (args.out/'run.log').open('wb') as log:
            proc=subprocess.Popen(ssh+[shlex.join(d+['start','-a',builder])],stdout=log,stderr=subprocess.STDOUT)
            with (args.out/'resources.jsonl').open('a') as samples:
                while proc.poll() is None:
                    data=remote(d+['stats','--no-stream','--format','{{json .}}',builder,db]).stdout.decode()
                    samples.write(json.dumps({'elapsed':time.monotonic()-began,'stats':[json.loads(x) for x in data.splitlines() if x]})+'\n'); samples.flush()
                    time.sleep(10)
            code=proc.wait()
        report['seconds']=time.monotonic()-began
        report['state']=state=json.loads(remote(d+['inspect','--format','{{json .State}}',builder]).stdout)
        assert code==state['ExitCode']==0 and not state['OOMKilled'], 'native SQL/race/build failed'
        data=remote(d+['cp',builder+':/audit/recovery-audit.test','-']).stdout
        with tarfile.open(fileobj=io.BytesIO(data)) as archive:
            binary=archive.extractfile(archive.getmembers()[0]).read()
        output=args.out/'recovery-audit.test'; output.write_bytes(binary); output.chmod(0o755)
        report['binary']={'bytes':len(binary),'sha256':hashlib.sha256(binary).hexdigest()}
        assert all(hashlib.sha256((ROOT/name).read_bytes()).hexdigest()==value for name,value in report['source_sha256'].items())
        report['status']='passed'
    except BaseException as error:
        report['status']='failed'
        report['error']=str(error); raise
    finally:
        for name in reversed(created):
            report.setdefault('cleanup',{})[name]=remote(d+['rm','-fv',name]).returncode
        if network:report.setdefault('cleanup',{})[token]=remote(d+['network','rm',token]).returncode
        save()
    print(json.dumps({'status':report['status'],'seconds':report['seconds']}))


if __name__=='__main__':main()
