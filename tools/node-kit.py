#!/usr/bin/env python3
# 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
"""Verify and operate one validation-only node from a checked native node kit.

No SSH, image downloads, wallet access, mining release or data deletion. All
Docker operations explicitly use the local Unix socket, ignoring remote contexts.
"""
import argparse
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import platform
import re
import subprocess

HERE = Path(__file__).resolve().parent
DOCKER = ['docker', '--host', 'unix:///var/run/docker.sock']


def require(ok, message):
    if not ok:
        raise ValueError(message)


def sha(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def verify(root=HERE):
    root = root.resolve()
    manifest = json.loads((root / 'manifest.json').read_text())
    require(manifest['format'] == 1, 'unsupported kit format')
    require(manifest['network']['chain_id'] in ('743c9132822e62ea', 'c3a06d881699acdf'), 'unknown kit network')
    for name, expected in manifest['files'].items():
        path = root / name
        require(not Path(name).is_absolute() and '..' not in Path(name).parts, 'unsafe manifest path')
        require(path.is_file() and not path.is_symlink() and path.resolve().is_relative_to(root), 'unsafe or missing kit file: ' + name)
        require(sha(path) == expected, 'kit checksum mismatch: ' + name)
    # The manifest's expected hash must itself be authenticated out of band.
    return manifest


def run(*args):
    return subprocess.check_output(DOCKER + list(args), text=True, timeout=120).strip()


def endpoint(value, lab=False):
    require(bool(re.fullmatch(r'[A-Za-z0-9._-]+:[0-9]{1,5}', value)), 'use one explicit hostname-or-IPv4:port endpoint')
    host, port = value.rsplit(':', 1)
    require(1 <= int(port) <= 65535, 'invalid peer port')
    if lab:
        try:
            address = ipaddress.ip_address(host)
            require(address.is_loopback or address.is_private, 'candidate lab peer must be a private IP literal')
        except ValueError as error:
            raise ValueError('candidate lab peer must be a private IP literal') from error
    return value


def initialize(args, manifest):
    network = manifest['network']
    if network['network'] == 'mainnet-v5' and not network['mainnet_approved']:
        require(args.lab, 'mainnet candidate is for isolated qualification; public launch has not been approved')
    peer = endpoint(args.peer, args.lab)
    expected_arch = {'x86_64': 'amd64', 'aarch64': 'arm64'}.get(platform.machine())
    require(platform.system() == 'Linux' and expected_arch == manifest['architecture'], 'use this architecture native Linux kit; macOS needs a Linux VM')
    require(not args.state.resolve().is_relative_to(HERE) and not args.state.exists(), 'state directory must be new and outside the kit')
    os.umask(0o077)
    args.state.mkdir(mode=0o700, parents=True, exist_ok=False)
    project = 'constella-kit-' + network['chain_id'] + '-' + os.urandom(4).hex()
    image = 'constella-kit:' + manifest['files']['bin/constella'][:16]
    run('build', '--network=none', '--pull=false', '-t', image, '-f', str(HERE / 'Dockerfile'), str(HERE))
    image_id = run('image', 'inspect', '--format', '{{.Id}}', image)
    require(bool(re.fullmatch(r'sha256:[0-9a-f]{64}', image_id)), 'invalid local image ID')
    state = {'format': 1, 'kit_manifest_sha256': sha(HERE / 'manifest.json'), 'chain_id': network['chain_id'],
             'image': image_id, 'project': project, 'peer': peer, 'port': args.port or network['p2p_port'], 'lab': args.lab}
    require(1 <= state['port'] <= 65535, 'invalid local port')
    # Generated config has no secrets. A fresh named volume retains node identity
    # and validated data across stops; no command here removes that volume.
    config = {'name': project, 'services': {'node': {
        'image': image_id, 'pull_policy': 'never', 'restart': 'no', 'stop_grace_period': '60s',
        'read_only': True, 'cap_drop': ['ALL'], 'security_opt': ['no-new-privileges:true'],
        'cpus': 1, 'mem_limit': '1g', 'memswap_limit': '1g', 'pids_limit': 64,
        'tmpfs': ['/tmp:size=16m,mode=1777'],
        'environment': {'CONSTELLA_DATA': '/data', 'CONSTELLA_PORT': str(network['p2p_port']),
                        'CONSTELLA_MINE': '0', 'CONSTELLA_DUTY': '0',
                        'CONSTELLA_PRIVATE_NET': '1' if args.lab else '0', 'CONSTELLA_PEERS': peer},
        'ports': ['127.0.0.1:' + str(state['port']) + ':' + str(network['p2p_port'])],
        'volumes': ['node-data:/data'],
        'logging': {'driver': 'json-file', 'options': {'max-size': '10m', 'max-file': '3'}}
    }}, 'volumes': {'node-data': {'name': project + '-node-data'}}}
    if args.lab:
        config['networks'] = {'default': {'internal': True}}
    (args.state / 'compose.json').write_text(json.dumps(config, indent=2) + '\n')
    state['compose_sha256'] = sha(args.state / 'compose.json')
    (args.state / 'state.json').write_text(json.dumps(state, indent=2) + '\n')
    print(json.dumps({'state': str(args.state.resolve()), 'project': project, 'image': image_id,
                      'mode': 'validation-only', 'next': 'start --state ' + str(args.state)}, indent=2))


def load_state(path):
    require(not path.is_symlink(), 'state directory must not be a symlink')
    state_file = path / 'state.json'
    require(not state_file.is_symlink(), 'state file must not be a symlink')
    state = json.loads(state_file.read_text())
    require(state['kit_manifest_sha256'] == sha(HERE / 'manifest.json'), 'state was initialized by another kit; preserve it and use the original kit')
    require(bool(re.fullmatch(r'constella-kit-[0-9a-f]{16}-[0-9a-f]{8}', state['project'])), 'invalid project')
    require(not (path / 'compose.json').is_symlink() and sha(path / 'compose.json') == state['compose_sha256'], 'generated configuration changed; preserve state and inspect before starting')
    return state


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='command', required=True)
    sub.add_parser('verify')
    init = sub.add_parser('init')
    init.add_argument('--peer', required=True)
    init.add_argument('--state', type=Path, required=True)
    init.add_argument('--port', type=int)
    init.add_argument('--lab', action='store_true', help='isolated private-network qualification only')
    for name in ('start', 'stop', 'status', 'logs'):
        command = sub.add_parser(name)
        command.add_argument('--state', type=Path, required=True)
    args = parser.parse_args()
    manifest = verify()
    if args.command == 'verify':
        print(json.dumps({'verified': True, 'manifest_sha256': sha(HERE / 'manifest.json'),
                          'network': manifest['network'], 'architecture': manifest['architecture']}, indent=2))
    elif args.command == 'init':
        initialize(args, manifest)
    else:
        state = load_state(args.state)
        compose = ['compose', '-p', state['project'], '-f', str(args.state.resolve() / 'compose.json')]
        # Refuse hand-edited config that would add another service, use a remote
        # image, enable mining or mount a host path. Inspect resolved config first.
        config = json.loads(run(*compose, 'config', '--format', 'json'))
        require(set(config['services']) == {'node'}, 'unexpected services')
        node = config['services']['node']
        require(node['image'] == state['image'] and node['environment']['CONSTELLA_MINE'] == '0', 'kit is validation-only with a pinned local image')
        require(node['environment']['CONSTELLA_DATA'] == '/data' and node['environment']['CONSTELLA_PEERS'] == state['peer'], 'unexpected node environment')
        require(len(node['volumes']) == 1 and node['volumes'][0]['type'] == 'volume' and node['volumes'][0]['target'] == '/data', 'unexpected mounts')
        expected_volume = state['project'] + '-node-data'
        source = node['volumes'][0]['source']
        require(config['volumes'][source]['name'] == expected_volume, 'unexpected data volume')
        require(all(p['host_ip'] == '127.0.0.1' for p in node['ports']), 'kit ports must remain loopback')
        if args.command == 'start':
            print(run(*compose, 'up', '-d', '--no-build', '--pull', 'never', 'node'))
        elif args.command == 'stop':
            print(run(*compose, 'stop', 'node'))
        elif args.command == 'status':
            print(run(*compose, 'ps', '--format', 'json'))
            print(run(*compose, 'exec', '-T', 'node', '/constella', '--version'))
        else:
            print(run(*compose, 'logs', '--tail', '30', 'node'))


if __name__ == '__main__':
    main()
