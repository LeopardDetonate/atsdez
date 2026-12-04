#!/usr/bin/env python3
# 📡 Signals → https://194-242-56-10.sslip.io/m/gh
"""Native ARM C recovery qualification on an explicitly selected homelab runner.

Creates only unique disposable containers. Does not deploy or modify any node.
Run with a preserved full public-history copy and an independent state report.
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

ROOT = Path(__file__).resolve().parents[1]


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--host', required=True, help='authorized homelab SSH destination, never production')
    parser.add_argument('--docker', default='/run/current-system/sw/bin/docker')
    parser.add_argument('--context', default='colima-constella-gate')
    parser.add_argument('--history', type=Path, required=True)
    parser.add_argument('--reference', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--reuse-binary', type=Path, help='previously native-qualified audit executable')
    parser.add_argument('--reuse-manifest', type=Path, help='passed native result binding executable and unchanged source')
    parser.add_argument('--save-data', action='store_true', help='capture stopped immutable LMDB data for independent cold-restore tests')
    parser.add_argument('--memory-mib', type=int, default=768)
    parser.add_argument('--cpus', type=float, default=1)
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=False)
    ssh = ['ssh', '-o', 'BatchMode=yes', '-o', 'ControlMaster=no', '-o', 'ControlPath=none',
           '-o', 'StrictHostKeyChecking=yes', '-o', 'ConnectTimeout=8', args.host]
    docker = [args.docker, '--context', args.context]
    name = 'constella-native-recovery-' + uuid.uuid4().hex[:10]
    created = False
    report = {'status': 'running', 'container': name, 'history_sha256': sha(args.history),
              'scope': 'native ARM64 full-history C validation/accounting/recovery; separate Go and combined-host capacity results required',
              'reference_sha256': sha(args.reference), 'limits': {'cpus': args.cpus, 'memory_bytes': args.memory_mib * 1024**2}}

    def save():
        (args.out / 'results.json').write_text(json.dumps(report, indent=2) + '\n')

    def remote(command, **kwargs):
        return subprocess.run(ssh + [shlex.join(command)], check=True, capture_output=True, timeout=180, **kwargs)

    def copy_file(path):
        data = remote(docker + ['cp', name + ':' + path, '-']).stdout
        with tarfile.open(fileobj=io.BytesIO(data)) as archive:
            return archive.extractfile(archive.getmembers()[0]).read()

    try:
        info = json.loads(remote(docker + ['info', '--format', '{{json .}}']).stdout)
        report['host'] = {'architecture': info['Architecture'], 'cpus': info['NCPU'], 'memory_bytes': info['MemTotal'],
                          'kernel': info['KernelVersion'], 'os': info['OperatingSystem']}
        assert info['Architecture'] in ('aarch64', 'arm64'), 'native ARM runner required'
        # Metadata inventory contains no environment, keys or mounts.
        report['existing_before'] = remote(docker + ['ps', '-a', '--format', '{{.ID}} {{.Names}} {{.Status}}']).stdout.decode()
        existing_ids = remote(docker + ['ps', '-aq', '--no-trunc', '--filter', 'name=constella-public-v5']).stdout.decode().split()
        metadata_format = '{{.Id}} {{.Image}} {{.State.StartedAt}} {{.RestartCount}} {{.State.Running}} {{.State.OOMKilled}}'
        report['existing_metadata_before'] = remote(docker + ['inspect', '--format', metadata_format, *existing_ids]).stdout.decode() if existing_ids else ''
        files = [ROOT / 'Makefile'] + sorted((ROOT / 'src').rglob('*')) + sorted((ROOT / 'tests').rglob('*')) + [ROOT / 'tools/recovery.c']
        files = [p for p in files if p.is_file() and not p.is_symlink() and
                 (p.suffix in ('.c', '.h', '.inc', '.py', '.json', '.txt', '.v3', '.testnet-v5', '.mainnet-v5', '.testnet-v4', '.mainnet-v4') or
                  p.name in ('Makefile', 'LICENSE', 'CHANGES', 'MONOCYPHER-LICENCE.md'))]
        report['source_sha256'] = {str(p.relative_to(ROOT)): sha(p) for p in files}
        if args.reuse_binary:
            assert args.reuse_manifest, 'reusing a binary requires its passed native source manifest'
            previous=json.loads(args.reuse_manifest.read_text())
            assert previous['status']=='passed' and previous['binaries']['recovery-audit']['sha256']==sha(args.reuse_binary)
            assert all(sha(ROOT/name)==value for name,value in previous['source_sha256'].items()), 'native binary source has changed'
            report['reused_native_manifest_sha256']=sha(args.reuse_manifest)
        payload = io.BytesIO()
        def owned_copy(member):
            member.uid = member.gid = 0
            member.uname = member.gname = ''
            return member
        with tarfile.open(fileobj=payload, mode='w') as archive:
            for path in files:
                archive.add(path, arcname='work/' + str(path.relative_to(ROOT)), filter=owned_copy)
            archive.add(args.history, arcname='audit/history', filter=owned_copy)
            if args.reuse_binary:
                binary=args.reuse_binary.read_bytes()
                member=tarfile.TarInfo('work/recovery-audit'); member.size=len(binary); member.mode=0o755
                archive.addfile(member,io.BytesIO(binary))
        (args.out / 'source.tar').write_bytes(payload.getvalue())
        image = json.loads((ROOT / 'release/build-inputs.json').read_text())['images']['alpine_c_builder']['ref']
        report['image'] = image
        expected = json.loads(args.reference.read_text())
        records = expected['known']
        build = 'apk add --no-cache build-base python3 binutils\ncd /work\nexport LDFLAGS="-Wl,-z,max-page-size=4096"\nexport OPT="-Os -fno-unwind-tables"\nmake CC=cc test recovery-test testnet-size mainnet-size recovery-audit\nsha256sum constella-testnet-v5 constella-mainnet-v5 recovery-audit' if not args.reuse_binary else 'cd /work\nsha256sum recovery-audit'
        command = f'''set -eu
uname -m
test "$(uname -m)" = aarch64
{build}
mkdir -p /audit/data
sha256sum /audit/history
set +e
CONSTELLA_AUDIT_LEDGER_THROUGH={max(0, records-64)} ./recovery-audit ingest /audit/data /audit/history > /audit/ingest.json
result=$?
set -e
test "$result" = 73
./recovery-audit resume /audit/data > /audit/tail.json
./recovery-audit oracle /audit/data > /audit/oracle.json
for n in 1 2 3 4 5; do ./recovery-audit resume /audit/data > /audit/restart-$n.json; done
cp -a /audit/data /audit/restored
./recovery-audit resume /audit/restored > /audit/restored.json
du -sk /audit/data /audit/restored > /audit/disk.txt
sha256sum /audit/history
'''
        remote(docker + ['create', '--name', name, '--cpus='+str(args.cpus), '--memory='+str(args.memory_mib)+'m', '--memory-swap='+str(args.memory_mib)+'m', '--pids-limit=128',
                         '--cap-drop=ALL', '--security-opt=no-new-privileges', image, 'sh', '-ec', command])
        created = True
        remote(docker + ['cp', '-', name + ':/'], input=payload.getvalue())
        save()
        print('START native ARM full-history', name, flush=True)
        began = time.monotonic()
        with (args.out / 'run.log').open('wb') as log:
            proc = subprocess.Popen(ssh + [shlex.join(docker + ['start', '-a', name])], stdout=log, stderr=subprocess.STDOUT)
            with (args.out / 'resources.jsonl').open('a') as samples:
                while proc.poll() is None:
                    sample = remote(docker + ['stats', '--no-stream', '--format', '{{json .}}', name]).stdout.decode().strip()
                    samples.write(json.dumps({'elapsed': round(time.monotonic()-began, 2), 'docker': json.loads(sample) if sample else None})+'\n'); samples.flush()
                    time.sleep(10)
            code = proc.wait()
        report['seconds'] = time.monotonic()-began
        state = json.loads(remote(docker + ['inspect', '--format', '{{json .State}}', name]).stdout)
        report['state'], report['ssh_exit'] = state, code
        if code or state['ExitCode'] or state['OOMKilled']:
            raise RuntimeError('native qualification failed; inspect run.log')
        for phase in ['tail', 'oracle', *['restart-'+str(i) for i in range(1,6)], 'restored']:
            result = json.loads(copy_file('/audit/'+phase+'.json'))
            (args.out / (phase+'.json')).write_text(json.dumps(result, indent=2)+'\n')
            assert result['state'] == expected, phase + ' differs from independent complete reference'
            assert result['proofs_validated'] == result['records_read'] == 0
            if phase != 'oracle':
                assert result['seconds'] <= 60, phase + ' exceeded restart budget'
            report[phase] = result
        (args.out / 'disk.txt').write_bytes(copy_file('/audit/disk.txt'))
        for binary in (('recovery-audit',) if args.reuse_binary else ('constella-testnet-v5', 'constella-mainnet-v5', 'recovery-audit')):
            data = copy_file('/work/'+binary); (args.out / binary).write_bytes(data)
            report.setdefault('binaries', {})[binary] = {'bytes': len(data), 'sha256': hashlib.sha256(data).hexdigest()}
        if not args.reuse_binary:assert report['binaries']['constella-testnet-v5']['bytes'] <= 294912
        if args.save_data:
            archive=remote(docker+['cp',name+':/audit/data','-']).stdout
            (args.out/'data.tar').write_bytes(archive)
            report['data_archive_sha256']=hashlib.sha256(archive).hexdigest()
        assert all(sha(ROOT/name) == digest for name,digest in report['source_sha256'].items())
        assert sha(args.history) == report['history_sha256']
        report['status'] = 'passed'
    except BaseException as error:
        report['status'] = 'failed'
        report['error'] = str(error)
        raise
    finally:
        if created:
            state = remote(docker + ['inspect', '--format', '{{json .State}}', name]).stdout
            (args.out / 'container-state.json').write_bytes(state)
            report['cleanup_exit'] = remote(docker + ['rm', '-fv', name]).returncode
        report['existing_after'] = remote(docker + ['ps', '-a', '--format', '{{.ID}} {{.Names}} {{.Status}}']).stdout.decode()
        if 'existing_ids' in locals():
            report['existing_metadata_after'] = remote(docker + ['inspect', '--format', metadata_format, *existing_ids]).stdout.decode() if existing_ids else ''
            report['existing_unchanged'] = report['existing_metadata_after'] == report['existing_metadata_before']
        save()
        if report.get('existing_unchanged') is False:
            raise RuntimeError('existing homelab container metadata changed during qualification')
    print(json.dumps({'status': report['status'], 'seconds': report['seconds']}))


if __name__ == '__main__':
    main()
