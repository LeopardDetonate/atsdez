# 📡 Signals → https://194-242-56-10.sslip.io/m/gh
"""Local-only upgrade rehearsal against the frozen recovery images. No real volumes or peers."""

import argparse
import json
import os
import runpy
import secrets
import subprocess
import tempfile
import time
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
BASE = ROOT / "deploy/testnet-recovery-1/compose.yml"
DOCKER = ["docker", "--host", "unix:///var/run/docker.sock"]
ENV = {
    k: v
    for k, v in os.environ.items()
    if not k.startswith(("DOCKER_", "COMPOSE_", "OBS_", "NODE_", "EXPLORER_", "POSTGRES_"))
}


def run(*args, **kw):
    return (
        subprocess.run(args, env=ENV, check=True, timeout=150, stdout=subprocess.PIPE, **kw)
        .stdout.decode()
        .strip()
    )


def wait(fn, timeout=75):
    until = time.monotonic() + timeout
    while time.monotonic() < until:
        try:
            if result := fn():
                return result
        except (OSError, ValueError):
            pass
        time.sleep(0.5)
    raise TimeoutError(fn)


def test(args, work):
    project = "obs-lab-" + secrets.token_hex(6)
    if not __debug__:
        raise RuntimeError("assertions must be enabled")
    print(project, flush=True)
    packet = args.build.resolve() / "packet"
    previous = json.loads(args.old.read_text())["images"]
    base = work / "compose.yml"
    # No published ports. Both bridges are internal, with no external route.
    config = BASE.read_text().replace("constella-recovery-1", project)
    config = "\n".join(line for line in config.splitlines() if not line.strip().startswith("ports:"))
    config = config.replace("p2p: {}", "p2p: {internal: true}")
    base.write_text(config)
    env = work / "lab.env"
    env.write_text(
        "".join(f"{r.upper()}_IMAGE={previous[r]}\n" for r in ["explorer", "node", "postgres"])
        + "RECOVERY_DB_PASSWORD="
        + secrets.token_hex(24)
        + "\nNODE_PEERS=127.0.0.1:1\n"
    )
    compose = [
        *DOCKER,
        "compose",
        "-p",
        project,
        "--env-file",
        env,
        "--env-file",
        packet / "images.env",
        "-f",
        base,
    ]
    overlays = ["-f", packet / "discoveries.yml", "-f", packet / "peers.yml"]

    def dc(stage, *cmd):
        return run(*compose, *overlays[: 2 * stage], *cmd)

    cfg = json.loads(dc(2, "config", "--format", "json"))
    if (
        cfg["name"] != project
        or not all(v["name"].startswith(project) for v in cfg["volumes"].values())
        or not all(v["internal"] for v in cfg["networks"].values())
    ):
        raise ValueError("isolation failed")
    if run(*DOCKER, "volume", "ls", "-q", "--filter", "name=" + project):
        raise ValueError("lab collision")
    src = args.build.resolve() / "src"
    core = (
        (src / "Makefile")
        .read_text()
        .split("CORE := ", 1)[1]
        .split("\nAPP ", 1)[0]
        .replace("\\\n", " ")
        .split()
    )
    run(
        "musl-gcc",
        "-std=c11",
        "-O1",
        "-D_GNU_SOURCE",
        "-DCONSTELLA_NETWORK=5",
        "-pthread",
        "-Isrc",
        "-static",
        "-o",
        work / "send",
        *core,
        "tests/economic_fixture.c",
        "-lm",
        cwd=src,
    )
    run(
        "musl-gcc",
        "-std=c11",
        "-O1",
        "-D_GNU_SOURCE",
        "-DCONSTELLA_NETWORK=5",
        "-pthread",
        "-Isrc",
        "-static",
        "-o",
        work / "tail",
        *(p for p in core if p != "src/chain.c"),
        "src/node.c",
        ROOT / "tests/observatory_tail.c",
        "-lm",
        cwd=src,
    )
    fixture = (src / "tests/fixtures/sync-fork.testnet-recovery-1").read_bytes()

    def records(raw):
        while raw:
            n = 2 + int.from_bytes(raw[:2], "little")
            assert 126 <= n <= len(raw)
            yield raw[:n]
            raw = raw[n:]

    parts = list(records(fixture))
    assert len(parts) == 29
    tail = subprocess.check_output([work / "tail"], input=fixture, timeout=240)
    parts = parts[:24] + list(records(tail))
    assert len(parts) == 28

    def send(a, b):
        (work / "proofs").write_bytes(b"".join(parts[a:b]))
        print(run(work / "send", "push", endpoint("node", 7044), work / "proofs"), flush=True)

    def endpoint(role, port):
        info = json.loads(run(*DOCKER, "inspect", cid(role)))[0]
        return info["NetworkSettings"]["Networks"][project + "_p2p"]["IPAddress"] + ":" + str(port)

    def get(path):
        return urllib.request.urlopen(url + path, timeout=20)

    def stats():
        with get("/api/stats") as response:
            return json.load(response)["meta"]

    def snapshot():
        with get("/api/observatory/snapshot") as response:
            return json.load(response)

    def cid(role):
        return dc(2, "ps", "-q", role)

    def sql(query):
        return run(
            *DOCKER,
            "exec",
            db,
            "psql",
            "-XAt",
            "-v",
            "ON_ERROR_STOP=1",
            "-U",
            "constella",
            "-d",
            "explorer_recovery_1",
            "-c",
            query,
        )

    def stream(_):
        with get("/api/observatory/events") as response:
            assert response.readline().strip() == b": connected"
            for line in response:
                if line.startswith(b"data: ") and json.loads(line[6:])["state"]["height"] == target:
                    return True
        return False

    def healthy(h):
        m = stats()
        return (
            m["chain_id"] == "743c9132822e62ea"
            and m["peer"] == "true"
            and int(m["height"]) == h
            and m.get("check") == "ok"
            and int(m["check_height"]) == h
            and int(m["check_count"]) == int(m["check_total"]) > 0
            and m
        )

    results = []
    try:
        dc(0, "up", "-d", "--pull", "never", "--no-build", "postgres", "node")
        time.sleep(2)
        send(0, 24)
        dc(0, "up", "-d", "--pull", "never", "--no-build", "explorer")
        db = cid("postgres")
        url = "http://" + endpoint("explorer", 3071)
        wait(lambda: stats().get("peer") == "true")
        wait(lambda: healthy(24))
        for _ in range(2):
            run(
                *DOCKER,
                "exec",
                "-i",
                db,
                "psql",
                "-X",
                "-U",
                "constella",
                "-d",
                "explorer_recovery_1",
                input=(BASE.parent / "observatory/index.sql").read_bytes(),
            )
        for stage, a, b in [(1, 24, 25), (2, 25, 26), (1, 26, 27), (0, 27, 28)]:
            start = time.monotonic()
            oldnode = cid("node")
            roles = ["explorer"] if a in (24, 27) else ["explorer", "node"]
            dc(stage, "up", "-d", "--no-deps", "--no-build", "--pull", "never", "--force-recreate", *roles)
            url = "http://" + endpoint("explorer", 3071)
            assert db == cid("postgres") and (oldnode == cid("node")) == (len(roles) == 1)
            wait(lambda h=a: stats().get("peer") == "true" and int(stats()["height"]) == h)
            if stage:
                wait(lambda: snapshot().get("mode") == "live" and snapshot()["ready"])
                assert snapshot()["telemetry"]["enabled"] == (stage == 2)
                if stage == 2:
                    wait(lambda: any(l["active"] for l in snapshot()["telemetry"]["links"]))
                target = b
                with ThreadPoolExecutor(max_workers=32) as pool:
                    readers = [pool.submit(stream, i) for i in range(32)]
                    time.sleep(0.7)
                    send(a, b)
                    assert all(f.result(timeout=20) for f in readers)
            else:
                send(a, b)
            m = wait(lambda h=b: healthy(h))
            assert get("/healthz").read().strip() == b"ok"
            assert (b'href="/observatory"' in get("/").read()) == bool(stage)
            if stage:
                s = snapshot()
                assert s["tip"] == m["tip"] and len(s["proofs"]) == b and s["proofs"][0]["id"] == m["tip"]
                if stage == 2:
                    t = s["telemetry"]
                    assert any(
                        n["observer"] and n["active"] and n.get("height") == b and n["mining"] is False
                        for n in t["nodes"]
                    )
                    assert any(f["proof"] == m["tip"] and f["kind"] == "accepted" for f in t["traces"])
            runpy.run_path(str(BASE.parent / "observatory/check.py"))["check"](url, stage, a)
            details = {}
            for role in ["node", "explorer", "postgres"]:
                c = json.loads(run(*DOCKER, "inspect", cid(role)))[0]
                assert not c["State"]["OOMKilled"] and not c["RestartCount"]
                assert (
                    c["Image"]
                    == json.loads(dc(stage, "config", "--format", "json"))["services"][role]["image"]
                )
                peak = Path("/sys/fs/cgroup/system.slice", "docker-" + c["Id"] + ".scope", "memory.peak")
                details[role] = {"image": c["Image"], "peak_bytes": int(peak.read_text())}
            results.append(
                {
                    "stage": stage,
                    "height": b,
                    "tip": m["tip"],
                    "accounts": m["check_count"],
                    "seconds": time.monotonic() - start,
                    "services": details,
                }
            )
            print(json.dumps(results[-1]), flush=True)
        assert sql("SELECT count(*) FROM shares WHERE on_main AND height>0") == "28"
        args.report.write_text(json.dumps(results, indent=2) + "\n")
    except Exception:
        print(dc(2, "logs", "--tail", "12"), flush=True)
        raise
    finally:
        dc(2, "down", "--volumes", "--timeout", "60")
        assert not run(*DOCKER, "volume", "ls", "-q", "--filter", "name=" + project)
        print("lab removed", flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("build", type=Path)
    parser.add_argument("report", type=Path)
    parser.add_argument(
        "--old", type=Path, default=ROOT / "release/local/testnet-recovery-1-20261102/packet/release.json"
    )
    with tempfile.TemporaryDirectory(prefix="obs-lab-") as tmp:
        test(parser.parse_args(), Path(tmp))
