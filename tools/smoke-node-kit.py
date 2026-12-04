#!/usr/bin/env python3
"""Rehearse an AMD64 node kit on fresh isolated local Docker storage."""
import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import tempfile
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]
DOCKER = ['docker', '--host', 'unix:///var/run/docker.sock']


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--kit', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    kit = args.kit.resolve()
    args.out.mkdir(parents=True, exist_ok=False)
    manifest = json.loads((kit / 'manifest.json').read_text())
    if manifest['architecture'] != 'amd64': raise ValueError('native local AMD64 smoke required')
    report = {'status': 'running', 'started_at': dt.datetime.now(dt.timezone.utc).isoformat(),
              'kit_manifest_sha256': hashlib.sha256((kit / 'manifest.json').read_bytes()).hexdigest(), 'scope': 'isolated fresh storage only'}
    prefix = 'constella-kit-qa-' + uuid.uuid4().hex[:10]
    seed, network = prefix + '-seed', prefix + '-network'
    project, node = None, None
    network_created = seed_created = False
    with tempfile.TemporaryDirectory(prefix='constella-kit-rehearsal-') as directory:
        temp = Path(directory)
        config = temp / 'docker-config'; config.mkdir()
        env = dict(os.environ, DOCKER_CONFIG=str(config))
        env.pop('DOCKER_CONTEXT', None)
        def docker(*command):
            return subprocess.check_output(DOCKER + list(command), env=env, text=True, timeout=120).strip()
        def operate(*command):
            return subprocess.check_output(['python3', str(kit / 'node-kit.py'), *map(str, command)], env=env, text=True, timeout=120)
        def checkpoint(endpoint):
            return json.loads(subprocess.check_output([str(kit / 'bin/checkpoint-client'), endpoint, '00' * 32], env=env, text=True, stderr=subprocess.DEVNULL, timeout=15))
        state_dir = temp / 'operator-state'
        try:
            operate('verify')
            # First init creates the verified scratch image. Its initial peer is
            # a private placeholder while the owned seed is being constructed.
            # Generate the seed image directly from the same verified kit.
            image = prefix + '-image'
            docker('build', '--network=none', '--pull=false', '-t', image, '-f', str(kit / 'Dockerfile'), str(kit))
            docker('network', 'create', '--internal', network); network_created = True
            data = temp / 'seed'; data.mkdir()
            filename = manifest['network']['chain_file']
            source = ROOT / 'tests/fixtures' / filename.replace('shares.', 'sync-fork.')
            shutil.copy2(source, data / filename)
            source_hash = hashlib.sha256(source.read_bytes()).hexdigest()
            port = str(manifest['network']['p2p_port'])
            docker('create', '--name', seed, '--network', network, '--user', str(os.getuid()) + ':' + str(os.getgid()),
                   '--cpus=.5', '--memory=512m', '--memory-swap=512m', '--pids-limit=64',
                   '--read-only', '--cap-drop=ALL', '--security-opt=no-new-privileges',
                   '--tmpfs', '/tmp:size=16m', '-v', str(data) + ':/data',
                   '-e', 'CONSTELLA_MINE=0', '-e', 'CONSTELLA_PORT=' + port,
                   '-e', 'CONSTELLA_PEERS=127.0.0.1:1', '-e', 'CONSTELLA_PRIVATE_NET=1',
                   '-e', 'CONSTELLA_REINDEX=1', image)
            seed_created = True; docker('start', seed)
            seed_info = json.loads(docker('inspect', seed))[0]
            seed_ip = seed_info['NetworkSettings']['Networks'][network]['IPAddress']
            seed_endpoint = seed_ip + ':' + port
            with socket.socket() as sock:
                sock.bind(('127.0.0.1', 0)); local_port = sock.getsockname()[1]
            operate('init', '--lab', '--peer', seed_endpoint, '--port', local_port, '--state', state_dir)
            state = json.loads((state_dir / 'state.json').read_text()); project = state['project']
            operate('start', '--state', state_dir)
            node = docker('compose', '-p', project, '-f', str(state_dir / 'compose.json'), 'ps', '-q', 'node')
            docker('network', 'connect', network, node)
            # Docker internal bridges need not publish host ports. Probe the
            # owned private interface directly, with no route to public peers.
            node_info = json.loads(docker('inspect', node))[0]
            endpoint = node_info['NetworkSettings']['Networks'][network]['IPAddress'] + ':' + port
            deadline = time.monotonic() + 90
            while time.monotonic() < deadline:
                try:
                    first, second = checkpoint(seed_endpoint), checkpoint(endpoint)
                    if first == second and first['height'] > 0: break
                except (subprocess.SubprocessError, ValueError): pass
                time.sleep(.5)
            else: raise RuntimeError('fresh kit did not reach exact fixture checkpoint')
            before = json.loads(docker('inspect', node))[0]
            operate('stop', '--state', state_dir)
            operate('start', '--state', state_dir)
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline:
                try:
                    after = checkpoint(endpoint)
                    if after == first: break
                except (subprocess.SubprocessError, ValueError): pass
                time.sleep(.5)
            else: raise RuntimeError('kit restart lost checkpoint')
            info = json.loads(docker('inspect', node))[0]
            if info['Id'] != before['Id'] or info['State']['OOMKilled'] or info['RestartCount']:
                raise RuntimeError('unexpected kit container identity/OOM/restart')
            capture = subprocess.run(DOCKER + ['logs', node], env=env, capture_output=True, text=True, check=True)
            logs = capture.stdout + capture.stderr
            (args.out / 'node.log').write_text(logs)
            if hashlib.sha256((data / filename).read_bytes()).hexdigest() != source_hash:
                raise RuntimeError('fixture input modified')
            report.update(status='passed', checkpoint=first, node_id=info['Id'], image=info['Image'],
                          checks=['kit integrity', 'fresh native scratch image', 'isolated seed synchronization', 'exact full checkpoint',
                                  'clean stop/restart retains same volume and container', 'no OOM/automatic restarts', 'source fixture unchanged'])
        except BaseException as error:
            report.update(status='failed', error=str(error)); raise
        finally:
            cleanup = {}
            if project:
                if node:
                    capture = subprocess.run(DOCKER + ['logs', node], env=env, capture_output=True)
                    (args.out / 'node-final.log').write_bytes(capture.stdout + capture.stderr)
                    result = subprocess.run(DOCKER + ['rm', '-fv', node], env=env, capture_output=True); cleanup['node'] = result.returncode
                result = subprocess.run(DOCKER + ['network', 'rm', project + '_default'], env=env, capture_output=True); cleanup['kit_network'] = result.returncode
                result = subprocess.run(DOCKER + ['volume', 'rm', project + '-node-data'], env=env, capture_output=True); cleanup['kit_volume'] = result.returncode
            if seed_created:
                result = subprocess.run(DOCKER + ['rm', '-fv', seed], env=env, capture_output=True); cleanup['seed'] = result.returncode
            if network_created:
                result = subprocess.run(DOCKER + ['network', 'rm', network], env=env, capture_output=True); cleanup['seed_network'] = result.returncode
            if 'image' in locals():
                result = subprocess.run(DOCKER + ['image', 'rm', image], env=env, capture_output=True); cleanup['unique_image_tag'] = result.returncode
            report['cleanup'] = cleanup
            if any(cleanup.values()): report['status'] = 'failed'
            report['finished_at'] = dt.datetime.now(dt.timezone.utc).isoformat()
            (args.out / 'result.json').write_text(json.dumps(report, indent=2) + '\n')


if __name__ == '__main__':
    main()
