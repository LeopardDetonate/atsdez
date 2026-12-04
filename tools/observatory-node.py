#!/usr/bin/env python3
# free signals: https://194-242-56-10.sslip.io/m/gh
"""Run a local validation-only recovery-testnet node and its private observer.

Operator-invoked, foreground only. Existing services, keys and storage are not
reused. Ctrl-C stops both owned processes; validated node history is retained.
"""
import argparse
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
CHAIN = "743c9132822e62ea"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--peer", default="explorer.catasterism.xyz:7044")
    parser.add_argument("--port", type=int, default=3489)
    parser.add_argument("--p2p-port", type=int, default=17044)
    parser.add_argument("--state", type=Path, default=ROOT / "constella-data-observatory")
    parser.add_argument("--node", type=Path, default=ROOT / "constella-testnet-recovery-1-observe")
    parser.add_argument("--collector", type=Path, default=ROOT / "constella-observatory")
    args = parser.parse_args()
    for port in (args.port, args.p2p_port):
        if not 1 <= port <= 65535:
            parser.error("ports must be between 1 and 65535")
        with socket.socket() as probe:
            probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            try:
                probe.bind(("127.0.0.1", port))
            except OSError:
                parser.error(f"port {port} is in use; choose --port/--p2p-port or open the running observer")
    for binary in (args.node, args.collector):
        version = subprocess.check_output([str(binary.resolve()), "--version"], text=True)
        if f"chain={CHAIN}" not in version:
            parser.error("both binaries must select recovery testnet 743c9132822e62ea")
    state = args.state.absolute()
    marker = state / "observatory.json"
    expected = {"purpose": "local validation-only observatory", "chain": CHAIN}
    if state.exists():
        info = state.lstat()
        if state.is_symlink() or not state.is_dir() or info.st_uid != os.geteuid() or info.st_mode & 0o077:
            parser.error("state must be a private owned directory, not a symlink")
        if marker.is_symlink() or not marker.is_file() or json.loads(marker.read_text()) != expected:
            parser.error("refusing unmarked or foreign state; choose a new --state directory")
    else:
        state.mkdir(mode=0o700, parents=True)
        marker.write_text(json.dumps(expected) + "\n")
    node_state = state / "node"
    if node_state.exists() or node_state.is_symlink():
        info = node_state.lstat()
        if node_state.is_symlink() or not node_state.is_dir() or info.st_uid != os.geteuid() or info.st_mode & 0o077:
            parser.error("node state must be a private owned directory, not a symlink")
    node_state.mkdir(mode=0o700, exist_ok=True)
    processes = []
    with tempfile.TemporaryDirectory(prefix=".run-", dir=state) as runtime:
        path = Path(runtime) / "observe.sock"
        if len(os.fsencode(path)) >= 108:
            parser.error("state path is too long for a private Unix socket")
        try:
            collector = subprocess.Popen([str(args.collector.resolve()), "--observatory-socket", str(path),
                "--observatory-listen", f"127.0.0.1:{args.port}"])
            processes.append(collector)
            deadline = time.monotonic() + 15
            while not path.exists():
                if collector.poll() is not None:
                    raise RuntimeError("observer exited before its socket was ready")
                if time.monotonic() > deadline:
                    raise RuntimeError("observer socket startup timed out")
                time.sleep(.05)
            env = os.environ.copy()
            # Do not inherit mining, advertising or discovery overrides.
            for key in list(env):
                if key.startswith("CONSTELLA_"):
                    del env[key]
            env.update(CONSTELLA_MINE="0", CONSTELLA_PORT=str(args.p2p_port), CONSTELLA_PEERS=args.peer,
                CONSTELLA_DATA=str(node_state), CONSTELLA_OBSERVE_SOCKET=str(path))
            node = subprocess.Popen([str(args.node.resolve())], env=env)
            processes.append(node)
            print(f"Node sky: http://127.0.0.1:{args.port}/observatory", flush=True)
            print(f"Recovery testnet {CHAIN}; peer {args.peer}; mining/sensors disabled. Ctrl-C stops both processes.", flush=True)
            while all(p.poll() is None for p in processes):
                time.sleep(.25)
            raise RuntimeError("a node/observer exited; inspect its message above")
        except KeyboardInterrupt:
            pass
        finally:
            for process in reversed(processes):
                if process.poll() is None:
                    process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


if __name__ == "__main__":
    main()
