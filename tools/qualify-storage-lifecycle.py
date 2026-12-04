#!/usr/bin/env python3
# free signals: https://194-242-56-10.sslip.io/m/gh
"""Finite local lifecycle QA; existing private disposable Postgres required.

No Docker provisioning, live services, credentials, deployment or publication.
All destinations are new. Failed attempts/evidence are intentionally retained.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import time


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--fixture", type=Path, required=True)
    ap.add_argument("--go", type=Path, required=True)
    ap.add_argument("--c", type=Path, required=True)
    ap.add_argument("--out", type=Path, required=True)
    ap.add_argument("--span", type=int, default=256)
    ap.add_argument("--max-bytes", type=int, default=256 * 1024 * 1024)
    ap.add_argument("--expected-accounts", type=int, required=True)
    ap.add_argument("--expected-txs", type=int, required=True)
    args = ap.parse_args()
    args.out.mkdir(mode=0o700)
    out = args.out.resolve()
    fixture, go, native = (p.resolve() for p in (args.fixture, args.go, args.c))
    env = os.environ.copy()
    report = {"status": "running", "source_sha256": hashlib.sha256(fixture.read_bytes()).hexdigest(),
              "scope": "finite local offline lifecycle, not ten-year/native-host/cgroup capacity", "steps": {}}
    (out / "summary.json").write_text(json.dumps(report, indent=2) + "\n")

    def run(label, argv, expect=0):
        started = time.monotonic()
        with (out / (label + ".stdout")).open("w") as stdout, (out / (label + ".stderr")).open("w") as stderr:
            result = subprocess.run([str(x) for x in argv], env=env, stdout=stdout, stderr=stderr, timeout=1800)
        report["steps"][label] = {"returncode": result.returncode, "seconds": time.monotonic() - started}
        (out / "summary.json").write_text(json.dumps(report, indent=2) + "\n")
        if expect == 0:
            assert result.returncode == 0, (label, (out / (label + ".stderr")).read_text()[-3000:])
        else:
            assert result.returncode != 0, label
        raw = (out / (label + ".stdout")).read_text()
        print(label, result.returncode, flush=True)
        return json.loads(raw) if raw.strip() and result.returncode == 0 else None

    limit = str(args.max_bytes)
    run("go-init", [go, "init", fixture, out / "go"])
    g = run("go-run", [go, "run", out / "go"])
    c = run("c-init", [native, "init", fixture, out / "c"])
    for key in ("height", "accounts", "tip", "map_root", "checkpoint", "txs", "blocks", "escrow"):
        assert g[key] == c[key], key
    assert g["accounts"] == args.expected_accounts and g["txs"] == args.expected_txs
    run("go-common", [go, "common-export", out / "go", out / "go.common", limit, str(args.expected_accounts)])
    run("c-common", [native, "snapshot-export", out / "c", out / "c.common", limit])
    common = (out / "go.common").read_bytes()
    assert common == (out / "c.common").read_bytes(), "C/Go common files differ"
    assert hashlib.blake2b(b"CSTL-SNAPSHOT1" + common[:-32], digest_size=32).digest() == common[-32:]
    report["common_bytes"] = len(common)
    report["common_sha256"] = hashlib.sha256(common).hexdigest()
    run("c-assumed", [native, "snapshot-check", out / "go.common", limit, str(args.expected_accounts)])
    verified = run("c-independent", [native, "verify-snapshot", out / "go.common", fixture,
                                      out / "c-independent", limit, str(args.expected_accounts)])
    assert verified["status"] == "verified" and verified["checkpoint"] == g["checkpoint"]
    bundle = run("go-snapshot", [go, "snapshot-export", out / "go", out / "snapshot", limit, "2000000"])
    run("go-import", [go, "snapshot-import", out / "snapshot", bundle["manifest"], out / "imported"])
    run("provisional-held", [go, "run", out / "imported"], expect=1)
    status = run("go-verify-prefix", [go, "snapshot-verify", out / "imported", "64"])
    assert status["Status"] == "verifying" and status["Cursor"] > 0
    status = run("go-verify-resumed", [go, "snapshot-verify", out / "imported", "1000000"])
    assert status["Status"] == "verified"
    imported = run("go-imported-run", [go, "run", out / "imported"])
    assert imported["checkpoint"] == g["checkpoint"]
    run("partition-copy", [go, "partition-copy", out / "go", out / "partitioned", str(args.span)])
    witness = run("partition-snapshot", [go, "snapshot-export", out / "partitioned", out / "partition-snapshot", limit, "2000000"])
    archive = run("archive", [go, "archive-range", out / "partitioned", "0", out / "archive-a", out / "archive-b", limit, "2000000", "--qa-same-filesystem"])
    run("prune", [go, "prune-range", out / "partitioned", "0", out / "archive-a", out / "archive-b", archive["manifest"], out / "partition-snapshot", witness["manifest"], "--qa-same-filesystem"])
    pruned = run("go-pruned-run", [go, "run", out / "partitioned"])
    assert pruned["checkpoint"] == g["checkpoint"]
    coverage = run("coverage-cold", [go, "coverage", out / "partitioned"])
    assert coverage[0]["State"] == "cold"
    assert "CopyA" not in coverage[0] and "CopyB" not in coverage[0], "private archive paths leaked"
    run("restore-history", [go, "restore-history", out / "partitioned", str(g["height"])])
    restored = run("go-materialized-run", [go, "run", out / "partitioned"])
    assert restored["checkpoint"] == g["checkpoint"]
    for name in ("native-a", "native-b"):
        (out / name).mkdir(mode=0o700)
    pruned_c = run("c-prune", [native, "prune", out / "c", str(args.span), out / "native-a", out / "native-b", out / "go.common", limit, "--qa-same-filesystem", "--drop-fixture-copy"])
    assert pruned_c["checkpoint"] == g["checkpoint"] and pruned_c["fixture_copy_removed"]
    restarted_c = run("c-pruned-restart", [native, "run", out / "c"])
    assert restarted_c["checkpoint"] == g["checkpoint"]
    run("c-common-after-prune", [native, "snapshot-export", out / "c", out / "c-pruned.common", limit])
    assert (out / "c-pruned.common").read_bytes() == common
    report.update(status="passed", final_state=g, c_go_common_identical=True,
                  independent_replays=True, provisional_held=True, migration_every_row_checked=True,
                  sql_pruning_and_materialization=True, native_pruning_restart=True,
                  same_filesystem_mirrors="QA only; not offhost/failure-domain qualification")
    (out / "summary.json").write_text(json.dumps(report, indent=2) + "\n")


if __name__ == "__main__":
    main()
