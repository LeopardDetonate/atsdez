#!/usr/bin/env python3
# 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
"""Hold/release a separately commissioned physical mainnet miner. Never cloud."""
import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import urllib.request

ROOT = Path(__file__).resolve().parents[1]
PROJECT = 'constella-mainnet-v5-miner'
DOCKER = ['docker', '--host', 'unix:///var/run/docker.sock']


def require(ok, message):
    if not ok: raise ValueError(message)


def genesis_reached(network, now):
    start = network.get('genesis_time')
    return type(start) is int and 0 < start <= now.timestamp()


def checkpoint_ok(public, local, network, now, genesis=False):
    try:
        if not genesis_reached(network, now): return False
        meta = public['meta']
        if meta['network'] != 'mainnet' or meta['chain_id'] != network['chain_id'] or local['chain_id'] != network['chain_id']: return False
        if meta['peer'] != 'true' or meta['check'] != 'ok': return False
        if int(meta['check_count']) != int(meta['check_total']): return False
        for key in ('updated_at', 'check_at'):
            age = (now - dt.datetime.fromisoformat(meta[key].replace('Z', '+00:00'))).total_seconds()
            if not 0 <= age < 90: return False
        if type(local['height']) is not int or local['height'] < 0: return False
        if meta['height'] != str(local['height']) or meta['tip'] != local['tip']: return False
        if not re.fullmatch(r'[a-f0-9]{64}', local['tip']): return False
        if local['height'] == 0:
            return (genesis and local['tip'] == network['genesis_id'] and
                    all(meta[k] == '0' for k in ('check_height', 'check_count', 'check_total',
                                                'escrow', 'txs', 'sci_paid', 'sci_claims', 'blocks')) and
                    bool(local['accounts']) and
                    all(row[k] == '0' for row in local['accounts'].values() for k in ('amount', 'nonce', 'next')))
        return not genesis and int(meta['check_count']) > 0
    except (AttributeError, KeyError, ValueError, TypeError):
        return False


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=['hold', 'release'])
    parser.add_argument('--env-file', type=Path, required=True)
    parser.add_argument('--manifest', type=Path, required=True)
    parser.add_argument('--expected-image', required=True)
    parser.add_argument('--checkpoint-client', type=Path)
    parser.add_argument('--explorer')
    parser.add_argument('--genesis-bootstrap', action='store_true')
    parser.add_argument('--receipt', type=Path)
    args = parser.parse_args()
    manifest = args.manifest.read_bytes()
    network = json.loads(manifest)
    require(network['network'] == 'mainnet-v5' and network['chain_id'] == 'c3a06d881699acdf', 'wrong profile; requalify after any identity change')
    require(re.fullmatch(r'sha256:[a-f0-9]{64}', args.expected_image), 'pin the full qualified image ID')
    if args.action == 'release':
        require(network['mainnet_approved'] is True and network['network_frozen'] is True, 'mainnet is not approved/frozen; mining stays held')
        require(not network.get('launch_hold'), 'mainnet launch hold remains in effect')
        require(genesis_reached(network, dt.datetime.now(dt.timezone.utc)), 'genesis time missing or not reached')
        # The compiled v5 identity remains pinned until a replacement packet
        # is qualified. A changed timestamp alone must never authorize mining.
        require(network['genesis_time'] == 1795996800 and
                network['genesis_id'] == 'd7038d69d89efe5dd79c80cecfdd61771ac146e5644e39de3e225067398cc7fa',
                'wrong genesis; requalify after any identity change')
        require(args.checkpoint_client and args.explorer and args.receipt, 'release needs matching client, approved Explorer and a new receipt path')
        require(args.explorer.startswith('https://') and args.explorer.rstrip('/') == network['explorer'].rstrip('/'),
                'use the approved HTTPS mainnet Explorer')
        require(not args.receipt.exists(), 'never overwrite release evidence')
    compose = DOCKER + ['compose', '--env-file', str(args.env_file.resolve()), '-p', PROJECT,
                        '-f', str(ROOT / 'deploy/mainnet/compose.miner.yml')]
    def run(command):
        return subprocess.check_output(command, text=True, timeout=45).strip()
    def cp(*command): return run(compose + list(command))
    config = json.loads(cp('config', '--format', 'json'))
    require(set(config['services']) == {'node', 'temperature'}, 'never operate a cloud or database stack')
    def inspect():
        identifier = cp('ps', '-q', 'node')
        require(identifier and '\n' not in identifier, 'one running physical miner required')
        node = json.loads(run(DOCKER + ['inspect', identifier]))[0]
        env = dict(s.split('=', 1) for s in node['Config']['Env'])
        require(node['Config']['Labels'].get('com.docker.compose.project') == PROJECT, 'wrong miner project')
        require(node['Image'] == args.expected_image and node['State']['Running'] and not node['State']['OOMKilled'], 'wrong image or unhealthy miner')
        require(env.get('CONSTELLA_MINE') == '1' and env.get('CONSTELLA_TEMP_FILE') == '/thermal/mining_cpu_millidegrees', 'expected a held physical miner')
        require(re.fullmatch(r'[a-f0-9]{64}', env.get('CONSTELLA_ADDR', '')), 'invalid payout key')
        return node, env
    node, env = inspect()
    if args.action == 'hold':
        cp('exec', '-T', 'temperature', 'rm', '-f', '/thermal/mining_cpu_millidegrees')
        print('Mainnet mining held; validation continues.'); return
    cp('exec', '-T', 'temperature', 'sh', '-ec', 'test ! -e /thermal/mining_cpu_millidegrees; test ! -L /thermal/mining_cpu_millidegrees')
    binding = node['NetworkSettings']['Ports']['7045/tcp'][0]
    require(binding['HostIp'] == '127.0.0.1', 'expected loopback P2P binding')
    local = json.loads(run([str(args.checkpoint_client.resolve()), '127.0.0.1:' + binding['HostPort'], env['CONSTELLA_ADDR']]))
    require(set(local['accounts']) == {env['CONSTELLA_ADDR']}, 'checkpoint missing the requested payout key')
    request = urllib.request.Request(args.explorer.rstrip('/') + '/api/stats', headers={'Cache-Control':'no-cache'})
    with urllib.request.urlopen(request, timeout=15) as response: public = json.load(response)
    require(checkpoint_ok(public, local, network, dt.datetime.now(dt.timezone.utc), args.genesis_bootstrap), 'no fresh matching full checkpoint; stays held')
    again, current_env = inspect()
    require((again['Id'], again['Image'], again['State']['StartedAt'], current_env) == (node['Id'], node['Image'], node['State']['StartedAt'], env), 'miner changed during check; stays held')
    cap = int(env['CONSTELLA_TEMP_MAX']) * 1000
    require(40000 <= cap <= 90000, 'invalid temperature cap')
    # Genuine helper output only. No bypass or sensor generation occurs here.
    script = ('test ! -e /thermal/mining_cpu_millidegrees; test ! -L /thermal/mining_cpu_millidegrees; '
              'test -f /thermal/cpu_millidegrees; test ! -L /thermal/cpu_millidegrees; '
              'value=$(cat /thermal/cpu_millidegrees); case "$value" in ""|*[!0-9]*) exit 1;; esac; '
              'age=$(( $(date +%s) - $(stat -c %Y /thermal/cpu_millidegrees) )); '
              'test "$age" -ge 0; test "$age" -le 3; test "$value" -ge 1000; test "$value" -lt ' + str(cap) + '; '
              'test "$(date +%s)" -ge ' + str(network['genesis_time']) + '; '
              'ln -s cpu_millidegrees /thermal/mining_cpu_millidegrees')
    os.umask(0o077)
    args.receipt.parent.mkdir(parents=True, exist_ok=True)
    # Prepare durable evidence BEFORE the side effect; retain it after failures.
    with args.receipt.open('x') as stream:
        json.dump({'at': dt.datetime.now(dt.timezone.utc).isoformat(), 'container': node['Id'], 'image': node['Image'],
                   'checkpoint': local, 'manifest_sha256': hashlib.sha256(manifest).hexdigest(),
                   'phase': 'release_requested; check actual duty and accepted shares separately'}, stream, indent=2)
        stream.flush(); os.fsync(stream.fileno())
    cp('exec', '-T', 'temperature', 'sh', '-eu', '-c', script)
    print('Mining gate released; verify actual duty, fresh telemetry and accepted shares. Receipt retained.')


if __name__ == '__main__':
    main()
