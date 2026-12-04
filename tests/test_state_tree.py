# 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
"""Independent full-rebuild oracle vs the transactional C/LMDB map.

Reference rebuild intentionally uses memory; the implementation being qualified
uses disk nodes and a path bounded by 256 bits. No production/network data.
"""
import hashlib
import json
import os
from pathlib import Path
import random
import subprocess
import struct
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
BINARY = Path(os.environ.get("CONSTELLA_STATE_TREE_TEST_BINARY", ROOT / "test_state_tree"))


def digest(domain, data=b""):
    return hashlib.blake2b(domain.encode() + data, digest_size=32).digest()


def location(depth, key):
    bits = int.from_bytes(key, "big")
    bits = bits >> (256-depth) << (256-depth) if depth else 0
    return depth.to_bytes(2, "big") + bits.to_bytes(32, "big")


def rebuild(records):
    """Canonical sorted rebuild, independent of the incremental algorithm."""
    def subtree(keys):
        if len(keys) == 1:
            loc = location(256, keys[0])
            return loc + digest("CSTL-STATE1-LEAF", loc + records[keys[0]])
        depth = 256 - (int.from_bytes(keys[0], "big") ^ int.from_bytes(keys[-1], "big")).bit_length()
        mask = 1 << (255-depth)
        split = next(i for i, key in enumerate(keys) if int.from_bytes(key, "big") & mask)
        left, right = subtree(keys[:split]), subtree(keys[split:])
        loc = location(depth, keys[0])
        return loc + digest("CSTL-STATE1-BRANCH", loc + left + right)
    if not records:
        return digest("CSTL-STATE1-EMPTY")
    return digest("CSTL-STATE1-ROOT", subtree(sorted(records)))


def reference_proof(records, key):
    """Produce proof bytes from an independently rebuilt sorted tree."""
    if not records:
        return b"STP1" + (257).to_bytes(2, "big") + bytes(98)

    def build(keys):
        if len(keys) == 1:
            loc = location(256, keys[0])
            return loc + digest("CSTL-STATE1-LEAF", loc + records[keys[0]]), None
        depth = 256 - (int.from_bytes(keys[0], "big") ^ int.from_bytes(keys[-1], "big")).bit_length()
        split = next(i for i, k in enumerate(keys) if (k[depth // 8] >> (7 - depth % 8)) & 1)
        left, right = build(keys[:split]), build(keys[split:])
        loc = location(depth, keys[0])
        return loc + digest("CSTL-STATE1-BRANCH", loc + left[0] + right[0]), (left, right)

    current, steps = build(sorted(records)), []
    while True:
        ref, children = current
        depth = int.from_bytes(ref[:2], "big")
        if location(depth, key) != ref[:34] or depth == 256:
            break
        direction = (key[depth // 8] >> (7 - depth % 8)) & 1
        steps.append(depth.to_bytes(2, "big") + children[1-direction][0])
        current = children[direction]
    return b"STP1" + current[0] + records.get(key, bytes(32)) + len(steps).to_bytes(2, "big") + b"".join(steps)


class Driver:
    def __init__(self, directory, map_bytes=None):
        env = dict(os.environ)
        if map_bytes:
            env["STATE_TREE_TEST_MAP_BYTES"] = str(map_bytes)
        self.process = subprocess.Popen([str(BINARY), str(directory)], stdin=subprocess.PIPE,
                                        stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, env=env)

    def command(self, value):
        self.process.stdin.write(value + "\n")
        self.process.stdin.flush()
        return self.process.stdout.readline().strip()

    def close(self, expected=0):
        self.process.stdin.close()
        self.process.wait(timeout=20)
        errors = self.process.stderr.read()
        self.process.stdout.close()
        self.process.stderr.close()
        if self.process.returncode != expected:
            raise AssertionError((self.process.returncode, expected, errors))


class StateTreeTests(unittest.TestCase):
    def checked(self, driver, command, records):
        line = driver.command(command)
        fields = line.split()
        self.assertGreaterEqual(len(fields), 2, line)
        self.assertEqual(fields[0], rebuild(records).hex())
        self.assertEqual(int(fields[1]), max(0, 2 * len(records)-1))
        return fields

    def test_random_update_delete_rebuild_and_proofs(self):
        rng = random.Random(20261203)
        keys = [rng.randbytes(32) for _ in range(150)]
        # Exercise every compressed-path split depth, including bit 255.
        keys.extend([bytes(32)] + [(1 << n).to_bytes(32, "big") for n in range(256)])
        records = {}
        with tempfile.TemporaryDirectory(prefix="constella-tree-") as directory:
            driver = Driver(directory)
            self.checked(driver, "root", records)
            try:
                for key in keys:
                    value = rng.randbytes(32)
                    records[key] = value
                    self.checked(driver, f"set {key.hex()} {value.hex()}", records)
                original = rebuild(records)
                for _ in range(200):
                    key = rng.choice(keys)
                    value = rng.randbytes(32)
                    records[key] = value
                    self.checked(driver, f"set {key.hex()} {value.hex()}", records)
                self.assertNotEqual(original, rebuild(records))
                for key in keys[::11] + [rng.randbytes(32) for _ in range(20)]:
                    fields = self.checked(driver, f"proof {key.hex()}", records)
                    self.assertEqual(int(fields[2]), int(key in records))
                    self.assertEqual(fields[3], reference_proof(records, key).hex())
                    self.assertEqual(driver.command(f"verify {key.hex()} {fields[0]} {fields[3]}"), f"verify {fields[2]}")
                    proof = bytearray.fromhex(fields[3])
                    for offset in [4, 33, 69, 70, 101, len(proof)-1]:
                        damaged = bytearray(proof); damaged[offset] ^= 1
                        self.assertEqual(driver.command(f"verify {key.hex()} {fields[0]} {damaged.hex()}"), "verify -1")
                    self.assertEqual(driver.command(f"verify {key.hex()} {fields[0]} {proof.hex()}00"), "verify -1")
                rng.shuffle(keys)
                for key in keys:
                    records.pop(key, None)
                    self.checked(driver, f"delete {key.hex()}", records)
                self.checked(driver, f"delete {keys[0].hex()}", records)
            finally:
                driver.close()

    def test_restart_abort_and_process_loss(self):
        key, value, replacement = bytes(32), bytes([1])*32, bytes([2])*32
        with tempfile.TemporaryDirectory(prefix="constella-tree-restart-") as directory:
            driver = Driver(directory)
            self.checked(driver, f"set {key.hex()} {value.hex()}", {key: value})
            self.assertEqual(driver.command(f"abort {key.hex()} {replacement.hex()}"), "aborted")
            self.checked(driver, "root", {key: value})
            driver.close()
            driver = Driver(directory)
            self.checked(driver, "root", {key: value})
            self.assertEqual(driver.command(f"crash {key.hex()} {replacement.hex()}"), "")
            driver.close(expected=73)
            driver = Driver(directory)
            self.checked(driver, "root", {key: value})
            self.checked(driver, f"set {key.hex()} {replacement.hex()}", {key: replacement})
            driver.close()

    def test_map_full_aborts_root_and_nodes(self):
        with tempfile.TemporaryDirectory(prefix="constella-tree-full-") as directory:
            driver = Driver(directory, 1024*1024)
            last = driver.command("root")
            failed = False
            try:
                for n in range(20000):
                    key = hashlib.sha256(str(n).encode()).digest()
                    line = driver.command(f"set {key.hex()} {bytes(32).hex()}")
                    if line == "error":
                        failed = True
                        self.assertEqual(driver.command("root"), last)
                        break
                    last = line
                self.assertTrue(failed, "fixture did not exhaust map")
            finally:
                driver.close()
            # Increasing the map is an explicit offline reopen, not data loss.
            driver = Driver(directory)
            self.assertEqual(driver.command("root"), last)
            self.assertNotEqual(driver.command(f"set {bytes(32).hex()} {bytes(32).hex()}"), "error")
            driver.close()

    def test_cross_language_fixed_vectors(self):
        vectors = json.loads((ROOT / "tests/fixtures/state-tree-v1.json").read_text())
        records = {}
        with tempfile.TemporaryDirectory(prefix="constella-tree-vectors-") as directory:
            driver = Driver(directory)
            try:
                for case in vectors["cases"]:
                    for op in case["operations"]:
                        self.assertNotEqual(driver.command(op), "error")
                        fields = op.split()
                        key = bytes.fromhex(fields[1])
                        if fields[0] == "set":
                            records[key] = bytes.fromhex(fields[2])
                        else:
                            records.pop(key, None)
                    self.assertEqual(case["root"], rebuild(records).hex())
                    self.assertEqual(driver.command("root").split()[0], case["root"])
                    for p in case["proofs"]:
                        self.assertEqual(p["encoded"], reference_proof(records, bytes.fromhex(p["key"])).hex())
                        fields = driver.command("proof " + p["key"]).split()
                        self.assertEqual(fields[3], p["encoded"])
                        self.assertEqual(int(fields[2]), p["found"])
            finally:
                driver.close()

    def test_typed_commitments(self):
        vectors = json.loads((ROOT / "tests/fixtures/state-commitment-v1.json").read_text())
        with tempfile.TemporaryDirectory(prefix="constella-state-codec-") as directory:
            driver = Driver(directory)
            try:
                for case in vectors["cases"]:
                    self.assertEqual(driver.command(f'codec {case["kind"]} {case["input"]}'), case["hash"], case["name"])
                self.assertEqual(driver.command("codec key3 " + bytes(32).hex()), "error")
                self.assertEqual(driver.command("codec checkpoint " + bytes(127).hex()), "error")
            finally:
                driver.close()

    def test_disk_accounts_are_owned_atomic_and_authenticated(self):
        records = {}
        with tempfile.TemporaryDirectory(prefix="constella-state-accounts-") as directory:
            driver = Driver(directory)
            addresses = [hashlib.sha256(str(i).encode()).digest() for i in range(500)]
            for i, addr in enumerate(addresses):
                numbers = struct.pack("<QQQ", i * 599, i, i * 2)
                key = digest("CSTL-STATE1-KEY", bytes([0]) + addr)
                records[key] = digest("CSTL-STATE1-ACCOUNT", addr + numbers)
                self.checked(driver, f"aset {addr.hex()} {numbers.hex()}", records)
            self.assertEqual(driver.command("acount"), "accounts 500")
            for i in range(0, 500, 17):
                self.assertEqual(driver.command(f"aget {addresses[i].hex()}"), f"account {i*599} {i} {i*2}")
            addr = addresses[17]
            self.assertEqual(driver.command(f"aabort {addr.hex()} {bytes(24).hex()}"), "aborted")
            self.assertEqual(driver.command(f"aget {addr.hex()}"), "account 10183 17 34")
            self.assertEqual(driver.command(f"acrash {addr.hex()} {bytes(24).hex()}"), "")
            driver.close(expected=73)
            driver = Driver(directory)
            self.checked(driver, "root", records)
            self.assertEqual(driver.command(f"aget {addr.hex()}"), "account 10183 17 34")
            driver.close()

    def test_corruption_is_a_local_error(self):
        for kind in ["account", "root", "missing-root"]:
            with self.subTest(kind=kind), tempfile.TemporaryDirectory(prefix="constella-state-corrupt-") as directory:
                driver = Driver(directory)
                self.assertNotEqual(driver.command(f"aset {bytes(32).hex()} {bytes(24).hex()}"), "error")
                driver.close()
                subprocess.run([str(BINARY), directory, "--damage", kind], check=True, timeout=10)
                driver = Driver(directory)
                command = "aget " + bytes(32).hex() if kind == "account" else "root"
                self.assertEqual(driver.command(command), "error")
                driver.close()


if __name__ == "__main__":
    unittest.main()
