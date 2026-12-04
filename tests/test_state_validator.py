"""Offline development validator guards and durable restart; no live data."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import shutil
import signal
import time
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
TOOL = ROOT / "constella-state-dev"
OTHER = ROOT / "constella-state-dev-mainnet"
FIXTURE = ROOT / "tests/fixtures/sync-fork.testnet-v5"


def invoke(*args, tool=TOOL):
    return subprocess.run([str(tool), *map(str, args)], text=True, capture_output=True, timeout=30)


class OfflineValidatorTests(unittest.TestCase):
    def test_import_restart_and_owned_account(self):
        original = hashlib.sha256(FIXTURE.read_bytes()).hexdigest()
        with tempfile.TemporaryDirectory(prefix="constella-state-cli-") as parent:
            target = Path(parent) / "development"
            first = invoke("init", FIXTURE, target)
            self.assertEqual(first.returncode, 0, first.stderr)
            a = json.loads(first.stdout)
            again = invoke("run", target)
            self.assertEqual(again.returncode, 0, again.stderr)
            self.assertIn("committed proofs are not replayed", again.stderr)
            self.assertEqual(json.loads(again.stdout), a)
            self.assertEqual(a["height"], 28)
            self.assertEqual(a["mode"], "offline-development")
            missing = invoke("run", target, "--account", "ff" * 32)
            self.assertEqual(missing.returncode, 0, missing.stderr)
            self.assertEqual(json.loads(missing.stdout)["account"], {"found": False, "balance": 0, "nonce": 0, "shares": 0})
            self.assertEqual((target / "shares.testnet-v5").read_bytes(), FIXTURE.read_bytes())
            self.assertFalse((target / "wallet.key").exists())
            self.assertFalse((target / "node.key").exists())
            restored = Path(parent) / "restored-development"
            shutil.copytree(target, restored)
            restored_result = invoke("run", restored)
            self.assertEqual(restored_result.returncode, 0, restored_result.stderr)
            self.assertEqual(json.loads(restored_result.stdout), a)
            before = (target / "ledger/data.mdb").read_bytes()
            refused = invoke("init", FIXTURE, target)
            self.assertNotEqual(refused.returncode, 0)
            self.assertEqual((target / "ledger/data.mdb").read_bytes(), before)
        self.assertEqual(hashlib.sha256(FIXTURE.read_bytes()).hexdigest(), original)

    def test_snapshot_verification_process_loss_holds_then_resumes(self):
        with tempfile.TemporaryDirectory(prefix="constella-snapshot-loss-") as parent:
            root = Path(parent)
            source, target, snapshot = root / "source", root / "replay", root / "state.snapshot"
            original = invoke("init", FIXTURE, source)
            self.assertEqual(original.returncode, 0, original.stderr)
            self.assertEqual(invoke("snapshot-export", source, snapshot, 1048576).returncode, 0)
            checked = invoke("snapshot-check", snapshot, 1048576, 1000)
            self.assertEqual(checked.returncode, 0, checked.stderr)
            self.assertEqual(json.loads(checked.stdout)["status"], "assumed")
            with (root / "stdout").open("w") as stdout, (root / "stderr").open("w") as stderr:
                process = subprocess.Popen([str(TOOL), "verify-snapshot", str(snapshot), str(FIXTURE), str(target), "1048576", "1000"], stdout=stdout, stderr=stderr)
                try:
                    marker = target / "verification.marker"
                    deadline = time.monotonic() + 10
                    while process.poll() is None and time.monotonic() < deadline:
                        if marker.exists() and marker.stat().st_size == 73:
                            os.kill(process.pid, signal.SIGSTOP)
                            break
                        time.sleep(0.001)
                    else:
                        self.fail("verifier exited before interruption point")
                    self.assertEqual(marker.read_bytes()[-1], 1)
                    held = invoke("run", target)
                    self.assertNotEqual(held.returncode, 0)
                    self.assertIn("held", held.stderr)
                finally:
                    if process.poll() is None:
                        process.kill()
                    process.wait(timeout=10)
            resumed = invoke("verify-resume", snapshot, target, 1048576, 1000)
            self.assertEqual(resumed.returncode, 0, resumed.stderr)
            self.assertEqual(json.loads(resumed.stdout)["status"], "verified")
            restarted = invoke("run", target)
            self.assertEqual(restarted.returncode, 0, restarted.stderr)
            self.assertEqual(json.loads(restarted.stdout)["checkpoint"], json.loads(original.stdout)["checkpoint"])

    def test_unmarked_foreign_tampered_and_identity_directories_refused(self):
        with tempfile.TemporaryDirectory(prefix="constella-state-cli-refuse-") as parent:
            target = Path(parent) / "development"
            target.mkdir(mode=0o700)
            self.assertNotEqual(invoke("run", target).returncode, 0)
            self.assertFalse((target / "ledger").exists())
            target.rmdir()
            self.assertEqual(invoke("init", FIXTURE, target).returncode, 0)
            before = (target / "ledger/data.mdb").read_bytes()
            self.assertNotEqual(invoke("run", target, tool=OTHER).returncode, 0)
            self.assertEqual((target / "ledger/data.mdb").read_bytes(), before)
            marker = target / "development.marker"
            saved = marker.read_bytes()
            damaged = bytearray(saved); damaged[20] ^= 1; marker.write_bytes(damaged)
            self.assertNotEqual(invoke("run", target).returncode, 0)
            marker.write_bytes(saved)
            identity = target / "node.key"
            identity.write_text("NOT-A-REAL-PRIVATE-KEY")
            identity.chmod(0)
            refused = invoke("run", target)
            self.assertNotEqual(refused.returncode, 0)
            self.assertNotIn("NOT-A-REAL-PRIVATE-KEY", refused.stderr)
            identity.unlink()
            target.chmod(0o755)
            self.assertNotEqual(invoke("run", target).returncode, 0)
            target.chmod(0o700)

    def test_symlinks_nonregular_source_and_invalid_address_refused(self):
        with tempfile.TemporaryDirectory(prefix="constella-state-cli-paths-") as parent:
            parent = Path(parent)
            source = parent / "source-link"; source.symlink_to(FIXTURE)
            self.assertNotEqual(invoke("init", source, parent / "bad").returncode, 0)
            self.assertFalse((parent / "bad").exists())
            fifo = parent / "fifo"; os.mkfifo(fifo)
            self.assertNotEqual(invoke("init", fifo, parent / "bad").returncode, 0)
            self.assertFalse((parent / "bad").exists())
            target = parent / "development"
            self.assertEqual(invoke("init", FIXTURE, target).returncode, 0)
            link = parent / "directory-link"; link.symlink_to(target, target_is_directory=True)
            self.assertNotEqual(invoke("run", link).returncode, 0)
            self.assertEqual(invoke("run", target, "--account", "invalid").returncode, 2)


if __name__ == "__main__":
    unittest.main()
