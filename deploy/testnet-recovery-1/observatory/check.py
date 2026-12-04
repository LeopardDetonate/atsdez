"""Read-only HTTP checks, also used by the disposable upgrade rehearsal."""

import argparse
import json
import re
import time
import urllib.request
from datetime import UTC, datetime

CHAIN = "743c9132822e62ea"
GENESIS = "822b4a2cc785891d30036f04d9827930d0237d493f253b6fe22a0310ce0c974b"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def age(timestamp):
    return (datetime.now(UTC) - datetime.fromisoformat(timestamp)).total_seconds()


def check(url, stage, after=-1):
    def get(path):
        return urllib.request.urlopen(url + path, timeout=12)

    def read(path):
        with get(path) as response:
            return json.load(response)

    with get("/healthz") as response:
        require(response.read().strip() == b"ok", "unhealthy Explorer")
    meta = read("/api/stats")["meta"]
    height = int(meta["height"])
    require(
        meta["chain_id"] == CHAIN and meta["network"] == "testnet" and meta["peer"] == "true",
        "wrong chain or no peer",
    )
    require(
        height > max(after, 0) and re.fullmatch("[0-9a-f]{64}", meta["tip"]), "waiting for advancing tip"
    )
    require(
        meta["check"] == "ok"
        and 0 < int(meta["check_count"]) == int(meta["check_total"])
        and 0 < int(meta["check_height"]) <= height
        and -5 <= age(meta["check_at"]) < 120,
        "full ledger check missing, incomplete or stale",
    )
    result = {k: meta[k] for k in ("height", "tip", "check", "check_at", "check_count", "check_total")}
    if not stage:
        return result
    with get("/observatory") as response:
        require(b"obs-canvas" in response.read(), "Observatory HTML missing")
    s = read("/api/observatory/snapshot")
    require(
        s["ready"] and s["connected"] and s["mode"] == "live" and -5 <= age(s["indexer_at"]) <= 30,
        "waiting for live committed data",
    )
    require(
        s["chain"] == CHAIN
        and s["genesis"] == GENESIS
        and s["height"] == height
        and s["tip"] == meta["tip"],
        "snapshot and stats differ, retry across a moving tip",
    )
    require(len(s["proofs"]) == min(128, height), "wrong proof count")
    tip = s["tip"]
    for i, proof in enumerate(s["proofs"]):
        require(proof["id"] == tip and proof["height"] == height - i, "broken proof window")
        tip = proof["prev"]
    t = s["telemetry"]
    require(t["enabled"] == (stage == 2), "unexpected telemetry mode")
    if stage == 1:
        require(not (t["nodes"] or t["links"] or t["traces"]), "unexpected public telemetry")
    else:
        observers = [n for n in t["nodes"] if n["observer"] and n["active"]]
        require(
            len(observers) == 1
            and observers[0].get("mining") is False
            and observers[0].get("height") == height
            and observers[0].get("tip") == s["tip"],
            "waiting for one validation-only observer at the same tip",
        )
        require(
            any(l["active"] and l["observer"] == observers[0]["id"] for l in t["links"]),
            "no active authenticated link",
        )
        result["telemetry"] = {key: t[key] for key in ("loss", "truncated", "rejected")}
    start = time.monotonic()
    with get("/api/observatory/events") as stream:
        require(stream.headers.get_content_type() == "text/event-stream", "wrong stream type")
        require(
            stream.readline().strip() == b": connected" and time.monotonic() - start < 5,
            "missing or buffered event stream",
        )
        for line in stream:
            if line.startswith(b"data: "):
                event = json.loads(line[6:])
                require(
                    event["state"]["chain"] == CHAIN and event["kind"] == "reset", "invalid stream reset"
                )
                return result
        raise ValueError("event stream ended before state")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("stage", type=int, choices=(0, 1, 2))
    parser.add_argument("--public", action="store_true")
    parser.add_argument("--after", type=int, default=-1)
    args = parser.parse_args()
    url = "https://explorer.catasterism.xyz" if args.public else "http://127.0.0.1:3072"
    print(json.dumps(check(url, args.stage, args.after), indent=2))
