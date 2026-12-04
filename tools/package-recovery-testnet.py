#!/usr/bin/env python3
# 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
"""Freeze the tested working tree and native recovery testnet artifacts, locally."""
import argparse
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import tarfile

ROOT = Path(__file__).resolve().parents[1]
PUBLIC_NEW = (
    'src/', 'explorer/', 'third_party/lmdb/', 'deploy/testnet-recovery-1/',
    'tests/fixtures/', 'tests/recovery_', 'tests/test_recovery_',
    'tools/recovery', 'tools/qualify-recovery-', 'tools/cache_evict.go',
    'tools/package-recovery-testnet.py', 'tests/test_recovery_launch.py',
    'docs/recovery.md', 'docs/recovery-qualification.md', 'docs/testnet-recovery-1.md',
    'release/testnet-recovery-1.json',
)


def digest(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def source_files():
    def names(*args):
        return subprocess.check_output(['git', 'ls-files', '-z', *args], cwd=ROOT).decode().split('\0')
    tracked = names()
    added = [n for n in names('--others', '--exclude-standard') if n.startswith(PUBLIC_NEW)]
    paths = sorted(set(tracked + added) - {''})
    assert not any(Path(p).name.lower() in ('agents.md', 'claude.md') for p in paths)
    return [p for p in paths if (ROOT / p).is_file() and not (ROOT / p).is_symlink()]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--amd64', type=Path, required=True)
    parser.add_argument('--arm64', type=Path, required=True)
    parser.add_argument('--node-image', required=True)
    parser.add_argument('--explorer-image', required=True)
    parser.add_argument('--evidence', type=Path, required=True)
    args = parser.parse_args()
    out = args.out.resolve()
    out.mkdir(parents=True, exist_ok=False)
    network = json.loads((ROOT / 'release/testnet-recovery-1.json').read_text())
    evidence = json.loads(args.evidence.read_text())
    assert evidence['status'] == 'passed'
    assert set(evidence['checks']) >= {'protocol', 'lifecycle', 'compose', 'backup', 'native', 'captured_full_history'}
    assert all(value == 'passed' for value in evidence['checks'].values())
    assert all(digest(ROOT / name) == value for name, value in evidence['runtime_source_sha256'].items())
    for name, expected in evidence['reports'].items():
        assert digest(ROOT / name) == expected, 'qualification evidence changed: ' + name
    record = {'status': 'qualified_local_launch_packet', 'chain_id': network['chain_id'],
              'base_revision': subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=ROOT).decode().strip(),
              'source_state': 'immutable working-tree snapshot; includes uncommitted recovery integration; not a published Git release',
              'network': network, 'images': {}, 'artifacts': {},
              'production_backup': 'Craig must capture, restore-verify and copy off host before start',
              'mining': 'held; cloud validation-only', 'mainnet_approved': False}
    record['qualification'] = evidence
    for role, image in [('node', args.node_image), ('explorer', args.explorer_image),
                        ('postgres', 'postgres:16-alpine@sha256:f4610795587492cd4fb887c2dc3de301b813278bb6f616992061141b5f15ac36'),
                        ('backup_reader', 'alpine:3.22@sha256:2e0b81d60597f449baa56dc25d355367869d2dca4cd57e866f1e2b52af3eb55f')]:
        record['images'][role] = subprocess.check_output(['docker', 'image', 'inspect', '--format', '{{.Id}}', image]).decode().strip()
    for arch, source in [('amd64', args.amd64), ('arm64', args.arm64)]:
        destination = out / arch
        destination.mkdir()
        for name in ('constella-testnet-recovery-1', 'constella-recovery-testnet-1', 'constella-explorer', 'constella-wallet', 'checkpoint-client'):
            path = source / name
            headers = subprocess.check_output(['readelf', '-lW', str(path)]).decode()
            assert 'INTERP' not in headers, 'static binary required: ' + str(path)
            if name == 'constella-testnet-recovery-1':
                assert path.stat().st_size <= 294912
            shutil.copy2(path, destination / name)
            (destination / name).chmod(0o755)
            record['artifacts'][arch + '/' + name] = {'sha256': digest(path), 'bytes': path.stat().st_size}
    files = source_files()
    with tarfile.open(out / 'source.tar', 'w') as archive:
        for name in files:
            info = archive.gettarinfo(str(ROOT / name), arcname=name)
            info.mtime = info.uid = info.gid = 0
            info.uname = info.gname = ''
            with (ROOT / name).open('rb') as stream:
                archive.addfile(info, stream)
    record['source_sha256'] = {name: digest(ROOT / name) for name in files}
    record['source_archive_sha256'] = digest(out / 'source.tar')
    # Operator files are usable without unpacking a second source archive.
    shutil.copytree(ROOT / 'deploy/testnet-recovery-1', out / 'deploy/testnet-recovery-1',
                    ignore=shutil.ignore_patterns('__pycache__', '*.env'))
    shutil.copy2(ROOT / 'docs/testnet-recovery-1.md', out / 'RUNBOOK.md')
    (out / 'docs').mkdir()
    for name in ('testnet-recovery-1.md', 'recovery.md', 'recovery-qualification.md', 'capacity.md'):
        shutil.copy2(ROOT / 'docs' / name, out / 'docs' / name)
    runbook = out / 'RUNBOOK.md'
    runbook.write_text(runbook.read_text().replace('(recovery-qualification.md)', '(docs/recovery-qualification.md)').replace('(recovery.md)', '(docs/recovery.md)'))
    shutil.copy2(ROOT / 'release/testnet-recovery-1.json', out / 'network.json')
    (out / '.dockerignore').write_text('**\n!amd64/\n!amd64/**\n!arm64/\n!arm64/**\n!licenses/\n!licenses/**\n!LICENSE\n!THIRD_PARTY_NOTICES.md\n!deploy/\n!deploy/testnet-recovery-1/\n!deploy/testnet-recovery-1/Dockerfile.artifact\n')
    reports = out / 'qualification'
    reports.mkdir()
    for name in evidence['reports']:
        target = reports / name.removeprefix('release/local/')
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(ROOT / name, target)
    for name in ('LICENSE', 'THIRD_PARTY_NOTICES.md'):
        shutil.copy2(ROOT / name, out / name)
    shutil.copytree(ROOT / 'third_party', out / 'licenses/third_party')
    for name, source in [('Monocypher', ROOT / 'src/vendor/MONOCYPHER-LICENCE.md'), ('LMDB', ROOT / 'src/vendor/lmdb/LICENSE')]:
        (out / 'licenses' / name).mkdir()
        shutil.copy2(source, out / 'licenses' / name / source.name)
    metadata = json.loads(subprocess.check_output(['cargo', 'metadata', '--manifest-path', str(ROOT / 'wallet/Cargo.toml'), '--locked', '--offline', '--format-version', '1']))
    for package in metadata['packages']:
        directory = Path(package['manifest_path']).parent
        notices = list(directory.glob('LICENSE*')) + list(directory.glob('COPYING*'))
        if package.get('license_file'):
            notices.append(directory / package['license_file'])
        for notice in set(notices):
            if notice.is_file() and notice.resolve().is_relative_to(directory.resolve()):
                target = out / 'licenses' / (package['name'] + '-' + package['version'])
                target.mkdir(exist_ok=True)
                shutil.copy2(notice, target / notice.name)
    for path in (ROOT / 'explorer/vendor').rglob('*'):
        if path.is_file() and any(s in path.name.upper() for s in ('LICENSE', 'LICENCE', 'PATENTS', 'COPYING')):
            target = out / 'licenses/go' / path.relative_to(ROOT / 'explorer/vendor')
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(path, target)
    (out / 'release.json').write_text(json.dumps(record, indent=2) + '\n')
    with (out / 'images-amd64.tar').open('xb') as stream:
        subprocess.run(['docker', 'save', *record['images'].values()], stdout=stream, check=True)
    (out / 'SHA256SUMS').write_text(''.join(digest(p) + '  ' + str(p.relative_to(out)) + '\n'
                                            for p in sorted(out.rglob('*')) if p.is_file()))
    with tarfile.open(str(out) + '.tar.gz', 'w:gz') as archive:
        archive.add(out, arcname=out.name)
    print(json.dumps({'packet': str(out), 'archive_sha256': digest(Path(str(out) + '.tar.gz')), 'chain_id': network['chain_id']}))


if __name__ == '__main__':
    main()
