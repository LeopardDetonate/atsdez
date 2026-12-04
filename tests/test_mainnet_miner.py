# 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
"""Mainnet mining gates use synthetic input only; no live sensor or miner."""
import datetime as dt
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location('mainnet_miner', ROOT / 'tools/mainnet-miner.py')
miner = importlib.util.module_from_spec(spec); spec.loader.exec_module(miner)


class Gates(unittest.TestCase):
    def checkpoint(self, height=42):
        network = json.loads((ROOT / 'release/mainnet-candidate.json').read_text())
        now = dt.datetime.fromtimestamp(network['genesis_time'], dt.timezone.utc)
        tip = 'ab' * 32 if height else network['genesis_id']
        public = {'meta': {'network': 'mainnet', 'chain_id': network['chain_id'], 'tip': tip, 'height': str(height),
                          'peer': 'true', 'check': 'ok', 'check_count': '1' if height else '0',
                          'check_total': '1' if height else '0', 'updated_at': now.isoformat(), 'check_at': now.isoformat()}}
        if not height:
            public['meta'].update(check_height='0', escrow='0', txs='0', sci_paid='0', sci_claims='0', blocks='0')
        local = {'chain_id': network['chain_id'], 'tip': tip, 'height': height,
                 'accounts': {'aa'*32: {'amount':'0','nonce':'0','next':'0'}}}
        return public, local, network, now

    def test_fresh_full_checkpoint(self):
        self.assertTrue(miner.checkpoint_ok(*self.checkpoint()))

    def test_network_tip_partial_stale_and_future_refuse(self):
        for key, value in [('network','testnet'), ('chain_id','743c9132822e62ea'), ('tip','cd'*32),
                           ('check_count','0'), ('peer','false'), ('height','41')]:
            public, local, network, now = self.checkpoint()
            public['meta'][key] = value
            self.assertFalse(miner.checkpoint_ok(public,local,network,now))
        for seconds in (-91, 5):
            public,local,network,now = self.checkpoint()
            public['meta']['check_at'] = (now + dt.timedelta(seconds=seconds)).isoformat()
            self.assertFalse(miner.checkpoint_ok(public,local,network,now))

    def test_genesis_needs_explicit_flag_exact_hash_and_zero_accounts(self):
        args = self.checkpoint(0)
        self.assertFalse(miner.checkpoint_ok(*args))
        self.assertTrue(miner.checkpoint_ok(*args, genesis=True))
        args[1]['accounts']['aa'*32]['amount'] = '1'
        self.assertFalse(miner.checkpoint_ok(*args, genesis=True))

    def test_genesis_time_boundary_and_fail_closed(self):
        start = dt.datetime(2027, 1, 1, tzinfo=dt.timezone.utc)
        for delta in (-1, 0, 1):
            public, local, network, _ = self.checkpoint(0)
            now = start + dt.timedelta(seconds=delta)
            network['genesis_time'] = int(start.timestamp())
            public['meta'].update(updated_at=now.isoformat(), check_at=now.isoformat())
            self.assertEqual(miner.checkpoint_ok(public, local, network, now, genesis=True), delta >= 0)
        for invalid in (None, -1, 0, True, '1798761600', 1798761600.0):
            self.assertFalse(miner.genesis_reached({'genesis_time': invalid}, start))
        self.assertFalse(miner.genesis_reached({}, start))

    def test_genesis_requires_real_probe_and_empty_ledger(self):
        self.assertFalse(miner.checkpoint_ok(*self.checkpoint(1), genesis=True))
        for key in ('check_height', 'check_count', 'check_total', 'blocks', 'txs', 'escrow', 'sci_claims', 'sci_paid'):
            args = self.checkpoint(0)
            args[0]['meta'][key] = '1'
            self.assertFalse(miner.checkpoint_ok(*args, genesis=True), key)
        args = self.checkpoint(0)
        args[1]['accounts'] = {}
        self.assertFalse(miner.checkpoint_ok(*args, genesis=True))

    def test_hold_and_future_genesis_refuse_before_docker(self):
        network = json.loads((ROOT / 'release/mainnet-candidate.json').read_text())
        network.update(mainnet_approved=True, network_frozen=True, genesis_time=4102444800)
        with tempfile.TemporaryDirectory() as directory:
            manifest = Path(directory) / 'synthetic.json'
            for hold, start, message in [('queued', 4102444800, 'launch hold'),
                                         ('', 4102444800, 'genesis time'), ('', 1, 'wrong genesis')]:
                manifest.write_text(json.dumps(dict(network, launch_hold=hold, genesis_time=start)))
                result = subprocess.run(['python3', str(ROOT / 'tools/mainnet-miner.py'), 'release',
                    '--env-file','/nonexistent/never-read.env', '--manifest',str(manifest),
                    '--expected-image','sha256:'+'a'*64], capture_output=True,text=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stderr)

    def test_current_candidate_refuses_release_before_docker(self):
        result = subprocess.run(['python3', str(ROOT / 'tools/mainnet-miner.py'), 'release',
            '--env-file','/nonexistent/never-read.env', '--manifest', str(ROOT / 'release/mainnet-candidate.json'),
            '--expected-image','sha256:'+'a'*64], capture_output=True,text=True)
        self.assertNotEqual(result.returncode,0)
        self.assertIn('not approved/frozen',result.stderr)

    def test_retired_candidate_cannot_release_even_with_approval_flags(self):
        network = json.loads((ROOT / 'release/mainnet-candidate.json').read_text())
        network.update(chain_id='e46fea4617869975', mainnet_approved=True, network_frozen=True)
        with tempfile.TemporaryDirectory() as directory:
            manifest = Path(directory) / 'retired-network.json'
            manifest.write_text(json.dumps(network))
            result = subprocess.run(['python3', str(ROOT / 'tools/mainnet-miner.py'), 'release',
                '--env-file', '/nonexistent/never-read.env', '--manifest', str(manifest),
                '--expected-image', 'sha256:'+'a'*64], capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('wrong profile', result.stderr)


if __name__ == '__main__': unittest.main()
