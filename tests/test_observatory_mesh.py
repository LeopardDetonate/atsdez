# 📡 Signals → https://194-242-56-10.sslip.io/m/gh
"""Isolated real C peers: authenticated stars, real proof relay and collector loss.

No external peers, production services, database, payout keys or mining daemons.
The bounded QA probe searches one real share; all three nodes use MINE=0.
"""
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request

ROOT = Path(__file__).resolve().parents[1]


def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def wait_for(read, predicate, seconds=20):
    deadline = time.monotonic() + seconds
    last = None
    while time.monotonic() < deadline:
        try:
            last = read()
            if predicate(last):
                return last
        except (OSError, urllib.error.URLError):
            pass
        time.sleep(.05)
    raise AssertionError(f"observation deadline expired; last={last}")


def run():
    children, handles = [], []
    with tempfile.TemporaryDirectory(prefix="cstl-mesh-") as temporary:
        root = Path(temporary)
        path = root / "observe.sock"
        http_port = port()
        ports = [port() for _ in range(3)]
        unused = port()

        def launch(args, name, env=None):
            log = (root / f"{name}.log").open("w")
            handles.append(log)
            child = subprocess.Popen(args, cwd=ROOT, env=env, stdout=log, stderr=subprocess.STDOUT)
            children.append(child)
            return child

        def collector(name):
            return launch([str(ROOT / "constella-observatory"), "--observatory-socket", str(path),
                "--observatory-listen", f"127.0.0.1:{http_port}"], name)

        def snapshot():
            with urllib.request.urlopen(f"http://127.0.0.1:{http_port}/api/observatory/snapshot", timeout=2) as response:
                return json.load(response)

        try:
            observer = collector("observer")
            wait_for(lambda: path.exists(), bool)
            nodes = []
            for i in range(3):
                env = {key: value for key, value in os.environ.items() if not key.startswith("CONSTELLA_")}
                env.update(CONSTELLA_MINE="0", CONSTELLA_PORT=str(ports[i]), CONSTELLA_DATA=str(root / f"node-{i}"),
                    CONSTELLA_PEERS=f"127.0.0.1:{ports[i-1] if i else unused}", CONSTELLA_OBSERVE_SOCKET=str(path))
                nodes.append(launch([str(ROOT / "constella-testnet-recovery-1-observe")], f"node-{i}", env))
            initial = wait_for(snapshot, lambda s: len([n for n in s["telemetry"]["nodes"] if n["observer"]]) == 3 and len(s["telemetry"]["links"]) == 4)
            graph = initial["telemetry"]
            identities = {n["id"] for n in graph["nodes"] if n["observer"]}
            assert len(graph["nodes"]) == 3
            endpoints = {}
            for identity in identities:
                edges = [e for e in graph["links"] if e["observer"] == identity]
                if len(edges) == 2:
                    endpoints["b"] = identity
                elif edges[0]["inbound"]:
                    endpoints["a"] = identity
                else:
                    endpoints["c"] = identity
            assert set(endpoints) == {"a", "b", "c"}
            with socket.create_connection(("127.0.0.1", ports[0]), timeout=2) as unauthenticated:
                unauthenticated.sendall(b"\0" * 7)
            time.sleep(.2)
            assert len(snapshot()["telemetry"]["nodes"]) == 3, "unauthenticated socket became a star"
            proof = subprocess.check_output([str(ROOT / "tests/observe-probe"), f"127.0.0.1:{ports[0]}"], timeout=120, text=True).strip()
            assert len(proof) == 64
            completed = wait_for(snapshot, lambda s: all(n.get("height") == 1 for n in s["telemetry"]["nodes"] if n["observer"]) and
                len({t["observer"] for t in s["telemetry"]["traces"] if t["proof"] == proof and t["kind"] == "accepted"}) == 3)
            traces = [t for t in completed["telemetry"]["traces"] if t["proof"] == proof]
            for source, target in [(endpoints["a"], endpoints["b"]), (endpoints["b"], endpoints["c"])]:
                for kind in ["queued", "written"]:
                    assert any(t["observer"] == source and t.get("peer") == target and t["kind"] == kind for t in traces), (kind, traces)
                assert any(t["observer"] == target and t.get("peer") == source and t["kind"] == "received" for t in traces), traces
            assert not any(t["replay"] for t in traces)
            pause_file = os.environ.get("OBSERVATORY_QA_PAUSE_FILE")
            if pause_file:
                pause = Path(pause_file)
                pause.write_text(json.dumps({"url": f"http://127.0.0.1:{http_port}/observatory", "proof": proof}) + "\n")
                wait_for(lambda: Path(pause_file + ".release").exists(), bool, 600)
            observer.terminate()
            assert observer.wait(timeout=8) == 0
            wait_for(lambda: not path.exists(), bool)
            observer = collector("observer-restarted")
            restored = wait_for(snapshot, lambda s: {n["id"] for n in s["telemetry"]["nodes"] if n["observer"]} == identities and
                len(s["telemetry"]["links"]) == 4 and all(n.get("height") == 1 for n in s["telemetry"]["nodes"] if n["observer"]), 25)
            assert all(n.poll() is None for n in nodes), "collector restart stopped a validator"
            assert restored["cursor"].split(":")[0] != initial["cursor"].split(":")[0]
            nodes[2].terminate()
            assert nodes[2].wait(timeout=8) == 0
            stale = wait_for(snapshot, lambda s: any(n["id"] == endpoints["c"] and not n["active"] for n in s["telemetry"]["nodes"]), 20)
            assert any(e["active"] for e in stale["telemetry"]["links"] if e["observer"] in {endpoints["a"], endpoints["b"]})
            summary = {"result": "PASS", "observers": 3, "authenticated_edges": 4, "proof": proof,
                "receipt_validation_queue_write": True, "collector_restart_without_node_restart": True,
                "unauthenticated_socket_excluded": True, "stale_reporter_detected": True, "external_peers": []}
            destination = os.environ.get("OBSERVATORY_QA_REPORT")
            if destination:
                Path(destination).write_text(json.dumps(summary, indent=2) + "\n")
            print(json.dumps(summary))
        except Exception:
            for log in sorted(root.glob("*.log")):
                print(f"{log.name}:\n{log.read_text()[-4000:]}")
            raise
        finally:
            for child in reversed(children):
                if child.poll() is None:
                    child.terminate()
                try:
                    child.wait(timeout=8)
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.wait()
            for handle in handles:
                handle.close()


if __name__ == "__main__":
    run()
