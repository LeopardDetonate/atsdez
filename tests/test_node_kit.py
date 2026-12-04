# 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
"""Node-kit integrity and launch refusal tests; no Docker daemon mutations."""
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location('node_kit', ROOT / 'tools/node-kit.py')
kit = importlib.util.module_from_spec(spec)
spec.loader.exec_module(kit)


class NodeKit(unittest.TestCase):
    def test_retired_mainnet_identity_is_not_a_current_kit(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            manifest = {'format': 1, 'network': {'chain_id': 'e46fea4617869975'}, 'files': {}}
            (root / 'manifest.json').write_text(json.dumps(manifest))
            with self.assertRaisesRegex(ValueError, 'unknown kit network'):
                kit.verify(root)

    def test_modified_unsafe_and_symlink_files_are_refused(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            data = root / 'node-kit.py'
            data.write_text('public fixture')
            manifest = {'format': 1, 'network': {'chain_id': '743c9132822e62ea'}, 'files': {'node-kit.py': kit.sha(data)}}
            (root / 'manifest.json').write_text(json.dumps(manifest))
            self.assertEqual(kit.verify(root), manifest)
            data.write_text('tampered')
            with self.assertRaises(ValueError): kit.verify(root)
            for path in ('../outside', '/outside'):
                manifest['files'] = {path: '00'}
                (root / 'manifest.json').write_text(json.dumps(manifest))
                with self.assertRaises(ValueError): kit.verify(root)
            data.unlink()
            (root / 'target').write_text('public fixture')
            data.symlink_to(root / 'target')
            manifest['files'] = {'node-kit.py': kit.sha(root / 'target')}
            (root / 'manifest.json').write_text(json.dumps(manifest))
            with self.assertRaises(ValueError): kit.verify(root)

    def test_candidate_needs_lab_before_docker_or_state_creation(self):
        from argparse import Namespace
        with tempfile.TemporaryDirectory() as directory, patch.object(kit, 'run') as docker:
            args = Namespace(state=Path(directory) / 'state', lab=False, peer='example.org:7045', port=None)
            with self.assertRaises(ValueError):
                kit.initialize(args, {'network': {'network': 'mainnet-v5', 'mainnet_approved': False}})
            docker.assert_not_called()
            self.assertFalse(args.state.exists())

    def test_lab_requires_private_literal_and_valid_port(self):
        self.assertEqual(kit.endpoint('172.18.0.2:7045', True), '172.18.0.2:7045')
        for value in ('example.org:7045', '8.8.8.8:7045', '127.0.0.1:0', '127.0.0.1:65536', '127.0.0.1:1\nMINE=1'):
            with self.subTest(value=value), self.assertRaises(ValueError): kit.endpoint(value, True)

    def test_generated_configuration_edits_cannot_start(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'manifest.json').write_text('{}')
            config = root / 'compose.json'
            config.write_text('{"services":{}}')
            state = {'kit_manifest_sha256': kit.sha(root / 'manifest.json'), 'compose_sha256': kit.sha(config),
                     'project': 'constella-kit-743c9132822e62ea-12345678'}
            (root / 'state.json').write_text(json.dumps(state))
            with patch.object(kit, 'HERE', root):
                self.assertEqual(kit.load_state(root), state)
                config.write_text('{"services":{"node":{"entrypoint":"unreviewed"}}}')
                with self.assertRaises(ValueError): kit.load_state(root)

    def test_cloud_compose_keeps_database_private_and_mining_off(self):
        import os
        import subprocess
        env = dict(os.environ, MAINNET_NODE_IMAGE='sha256:' + 'a' * 64,
                   MAINNET_EXPLORER_IMAGE='sha256:' + 'b' * 64,
                   MAINNET_DB_PASSWORD='c' * 64, MAINNET_PEERS='example.org:7045')
        raw = subprocess.check_output(['docker', 'compose', '--env-file', '/dev/null', '-f',
                    str(ROOT / 'deploy/mainnet/compose.yml'), 'config', '--format', 'json'], env=env, text=True)
        config = json.loads(raw)
        services = config['services']
        self.assertEqual(services['node']['environment']['CONSTELLA_MINE'], '0')
        self.assertEqual(services['node']['environment']['CONSTELLA_DUTY'], '0')
        self.assertNotIn('ports', services['postgres'])
        self.assertTrue(config['networks']['mainnet-database']['internal'])
        self.assertEqual(services['explorer']['ports'][0]['host_ip'], '127.0.0.1')
        self.assertTrue(all(name.startswith('constella-mainnet-v5-') for name in [v['name'] for v in config['volumes'].values()]))
        self.assertLess(sum(int(s['mem_limit']) for s in services.values()), 3 * 1024**3)


if __name__ == '__main__':
    unittest.main()
