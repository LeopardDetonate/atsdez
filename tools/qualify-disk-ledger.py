#!/usr/bin/env python3
"""Qualify the offline disk ledger on a preserved, previously generated fixture.

Creates a new local development copy. Never connects to a peer, reads a wallet,
operates a live node, changes approval flags, or modifies the input history.
"""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import re
import shutil
import struct
import subprocess
import time

ROOT = Path(__file__).resolve().parents[1]


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def main():
    if not __debug__:
        raise SystemExit("Qualification requires Python assertions; do not use -O or PYTHONOPTIMIZE")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--fixture", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--validator", type=Path, default=ROOT / "constella-state-dev-mainnet")
    parser.add_argument("--audit", type=Path, default=ROOT / "disk-ledger-audit-mainnet")
    parser.add_argument("--network-manifest", type=Path, default=ROOT / "release/mainnet-candidate.json")
    parser.add_argument("--expected-accounts", type=int)
    parser.add_argument("--expected-txs", type=int)
    args = parser.parse_args()
    fixture = args.fixture.absolute()
    if fixture.is_symlink() or not fixture.is_file():
        parser.error("fixture must be a regular, preserved history file")
    args.out.mkdir(parents=True, exist_ok=False)
    report = {"status": "running", "scope": "local offline C ledger integration; no SQL, native ARM, cgroup, pruning or ten-year capacity claim",
              "fixture": str(fixture), "fixture_sha256_before": sha256(fixture), "checks": [],
              "validator_sha256": sha256(args.validator), "audit_sha256": sha256(args.audit)}
    destination = args.out.absolute() / "development"

    def run(name, command):
        start = time.monotonic()
        with (args.out / (name + ".stdout.log")).open("w") as stdout, (args.out / (name + ".stderr.log")).open("w") as stderr:
            completed = subprocess.run(list(map(str, command)), stdout=stdout, stderr=stderr, timeout=1800, check=False)
        report["checks"].append({"name": name, "command": list(map(str, command)), "seconds": time.monotonic()-start, "exit_code": completed.returncode})
        if completed.returncode:
            raise RuntimeError(f"{name} failed with exit {completed.returncode}")

    try:
        run("initial", [args.validator, "init", fixture, destination])
        initial = json.loads((args.out / "initial.stdout.log").read_text())
        run("restart", [args.validator, "run", destination])
        assert json.loads((args.out / "restart.stdout.log").read_text()) == initial, "restart changed checkpoint"
        run("all-account-audit", [args.audit, destination])
        spec = importlib.util.spec_from_file_location("state_reference", ROOT / "tests/test_state_tree.py")
        reference = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(reference)
        digest = reference.digest
        records, account_addresses, context_heights = {}, set(), set()
        header, verified = None, False
        for line in (args.out / "all-account-audit.stdout.log").open():
            row = json.loads(line)
            if row["kind"] == "checkpoint":
                assert header is None and not records
                header = row
                for key in ["network", "height", "tip", "accounts", "map_root", "checkpoint", "escrow", "txs", "blocks", "science_paid", "science_claims"]:
                    assert row[key] == initial[key], key
            elif row["kind"] == "account":
                assert header is not None and not verified
                address = bytes.fromhex(row["address"])
                assert address not in account_addresses and len(address) == 32
                account_addresses.add(address)
                key = digest("CSTL-STATE1-KEY", bytes([0]) + address)
                value = digest("CSTL-STATE1-ACCOUNT", address + struct.pack("<QQQ", row["balance"], row["nonce"], row["shares"]))
                assert key not in records; records[key] = value
            elif row["kind"] == "context":
                assert header is not None and not verified and row["height"] not in context_heights
                context_heights.add(row["height"])
                raw, share_id = bytes.fromhex(row["raw"]), bytes.fromhex(row["id"])
                assert len(share_id) == 32 and 128 <= len(raw) <= 4096
                key = digest("CSTL-STATE1-KEY", bytes([2]) + bytes(24) + struct.pack(">Q", row["height"]))
                value = digest("CSTL-STATE1-CONTEXT", struct.pack("<Q", row["height"]) + share_id + struct.pack("<I", len(raw)) + raw)
                assert key not in records; records[key] = value
            elif row["kind"] == "verified":
                assert row["all_accounts"] and not verified
                verified = True
            else:
                raise AssertionError("unexpected audit record")
        assert header and verified and len(account_addresses) == header["accounts"]
        parameters = (ROOT / "src/params.h").read_text()
        constants = {name: int(re.search(r"^#define\s+" + name + r"\s+(\d+)", parameters, re.MULTILINE)[1])
                     for name in ["PPLNS_N", "SCI_WINDOW", "SCI_EPOCH"]}
        tail = max(constants["PPLNS_N"], constants["SCI_WINDOW"])
        lo = max(1, header["height"]-tail+1)
        start = ((lo-1)//constants["SCI_EPOCH"])*constants["SCI_EPOCH"]+1
        assert context_heights == set(range(start, header["height"]+1)), "incomplete continuation window"
        key = digest("CSTL-STATE1-KEY", bytes([1]) + bytes(32))
        records[key] = digest("CSTL-STATE1-TOTALS", struct.pack("<5Q", header["escrow"], header["txs"], header["science_paid"], header["blocks"], header["science_claims"]))
        root = reference.rebuild(records)
        assert root.hex() == header["map_root"], "independent Python map root mismatch"
        manifest = json.loads(args.network_manifest.read_text())
        assert header["network"] == manifest["chain_id"] and header["genesis"] == manifest["genesis_id"]
        cp = digest("CSTL-STATE1-CHECKPOINT", bytes.fromhex(header["network"]) + bytes.fromhex(header["genesis"]) + bytes.fromhex(header["tip"]) +
                    struct.pack("<QQQ", header["height"], header["accounts"], len(records)) + root)
        assert cp.hex() == header["checkpoint"], "independent Python checkpoint mismatch"
        if args.expected_accounts is not None:
            assert header["accounts"] == args.expected_accounts
        if args.expected_txs is not None:
            assert header["txs"] == args.expected_txs
        report["fixture_sha256_after"] = sha256(fixture)
        assert report["fixture_sha256_before"] == report["fixture_sha256_after"], "source changed"
        # All processes above exited. Copy the entire stopped development
        # state, retaining both chain and ledger stores; never copy live files.
        restored = args.out.absolute() / "restored-development"
        shutil.copytree(destination, restored)
        for name in ["state.lmdb/data.mdb", "ledger/data.mdb"]:
            assert sha256(destination / name) == sha256(restored / name), "stopped-copy hash mismatch"
        run("stopped-copy-restore", [args.validator, "run", restored])
        assert json.loads((args.out / "stopped-copy-restore.stdout.log").read_text()) == initial
        report.update(status="passed", checkpoint=header, independent_python_root=root.hex(),
                      independent_python_checkpoint=cp.hex(), verified_accounts=len(account_addresses),
                      verified_context_records=len(context_heights), merkle_records=len(records),
                      stopped_copy_restore=True,
                      allocated_bytes={name: (destination / name).stat().st_blocks * 512 for name in ["state.lmdb/data.mdb", "ledger/data.mdb"]})
    except Exception as error:
        report.update(status="failed", error=f"{type(error).__name__}: {error}")
        raise
    finally:
        (args.out / "summary.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps({"status": report["status"], "accounts": report["verified_accounts"], "transactions": header["txs"], "root": root.hex(), "evidence": str(args.out)}, indent=2))


if __name__ == "__main__":
    main()
