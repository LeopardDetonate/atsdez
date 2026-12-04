"""Craig-run AMD64 recovery deployment only. No remote Docker, builds or pulls."""

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
from pathlib import Path

from check import CHAIN, check, require

HERE = Path(__file__).resolve().parent
PROJECT = "constella-recovery-1"
BASE = Path("/opt") / PROJECT
LIVE = BASE / "deploy/testnet-recovery-1"
LOCAL = "http://127.0.0.1:3072"
ORIGINAL = {
    "node": "sha256:0f6902d4af5375e01b68edaaf4108c242e3d7116767659a4aac1845c6caff0a0",
    "explorer": "sha256:c063178ca899d7a7e5a5748334c2426f69905a11eca1da9be853b473d1b67b45",
    "postgres": "sha256:f4610795587492cd4fb887c2dc3de301b813278bb6f616992061141b5f15ac36",
}
OVERLAYS = ["discoveries.yml", "peers.yml"]


def docker(*args, **kwargs):
    # Do not let ambient Compose variables override either private env file.
    return (
        subprocess.run(
            ["docker", "--host", "unix:///var/run/docker.sock", *args],
            check=True,
            env={k: os.environ[k] for k in ("PATH", "HOME")},
            stdout=subprocess.PIPE,
            **kwargs,
        )
        .stdout.decode()
        .strip()
    )


def compose(stage, *cmd):
    files = ["-f", LIVE / "compose.yml"]
    for name in OVERLAYS[:stage]:
        files.extend(["-f", HERE / name])
    return docker(
        "compose",
        "-p",
        PROJECT,
        "--env-file",
        LIVE / "runtime.env",
        "--env-file",
        HERE / "images.env",
        *files,
        *cmd,
    )


def config(stage):
    cfg = json.loads(compose(stage, "config", "--format", "json"))
    services = cfg["services"]
    require(cfg["name"] == PROJECT and set(services) == set(ORIGINAL), "unexpected Compose project")
    require(services["node"]["environment"]["CONSTELLA_MINE"] == "0", "unsafe mining setting")
    require(
        cfg["networks"]["database"]["internal"] and not services["postgres"].get("ports"),
        "database exposed",
    )
    require(services["explorer"]["ports"][0]["host_ip"] == "127.0.0.1", "unexpected HTTP bind")
    return services


def inspect(role):
    return json.loads(docker("inspect", "--type", "container", f"{PROJECT}-{role}-1"))[0]


def verify_container(role, c, expected):
    labels = c["Config"]["Labels"]
    require(
        labels.get("com.docker.compose.project") == PROJECT
        and labels.get("com.docker.compose.service") == role,
        "foreign container",
    )
    require(c["Image"] == expected["image"], f"unexpected {role} image")
    require(c["State"]["Running"] and not c["State"]["OOMKilled"], f"{role} unhealthy")
    actual = dict(x.split("=", 1) for x in c["Config"]["Env"])
    for key, value in expected["environment"].items():
        require(actual.get(key) == value, f"{role} runtime drift at {key}")
    for key in [
        "EXPLORER_OBSERVATORY",
        "EXPLORER_OBSERVATORY_SOCKET",
        "CONSTELLA_OBSERVE_SOCKET",
        "EXPLORER_UI_DIR",
    ]:
        require(actual.get(key) == expected["environment"].get(key), f"unexpected {key}")
    host = c["HostConfig"]
    require(
        host["Memory"] == int(expected["mem_limit"])
        and host["NanoCpus"] == round(float(expected["cpus"]) * 1e9),
        f"{role} resource drift",
    )
    require(
        host["MemorySwap"] == host["Memory"] and host["PidsLimit"] == int(expected["pids_limit"]),
        f"{role} swap or PID limits differ",
    )
    if role == "postgres":
        require(not host["PortBindings"] and c["State"]["Health"]["Status"] == "healthy", "unsafe Postgres")
    else:
        require(host["ReadonlyRootfs"] and "ALL" in host["CapDrop"], f"{role} runtime protection missing")
        port = expected["ports"][0]
        binding = host["PortBindings"][str(port["target"]) + "/tcp"]
        require(
            len(binding) == 1
            and binding[0]["HostPort"] == str(port["published"])
            and binding[0]["HostIp"] == port["host_ip"],
            f"{role} port drift",
        )
    volumes = {m["Destination"]: (m.get("Name"), m["RW"]) for m in c["Mounts"] if m["Type"] != "tmpfs"}
    wanted = {}
    for v in expected.get("volumes", []):
        key = v["source"]
        name = PROJECT + ("_" if key == "observation" else "-") + key
        wanted[v["target"]] = (name, not v.get("read_only", False))
    require(volumes == wanted, f"unexpected {role} storage")


def validate(target=2):
    lock = json.loads((BASE / "release.json").read_text())
    require(
        lock["chain_id"] == CHAIN and all(lock["images"][k] == v for k, v in ORIGINAL.items()),
        "requires original November 2 recovery packet",
    )
    require(
        hashlib.sha256((LIVE / "compose.yml").read_bytes()).hexdigest()
        == "e1b18e0618334dca6b4c912b7045d9d67fc40bfb00bc8c5c793233c5d42540cc",
        "base Compose differs",
    )
    require((LIVE / "runtime.env").stat().st_mode & 0o077 == 0, "runtime.env must be private")
    baseline = config(0)
    for role, iid in ORIGINAL.items():
        require(baseline[role]["image"] == iid, "unexpected baseline")
    for stage in sorted({0, target}):
        for role, service in config(stage).items():
            iid = service["image"]
            require(re.fullmatch("sha256:[a-f0-9]{64}", iid), "unlocked image")
            image = json.loads(docker("image", "inspect", iid))[0]
            require(image["Id"] == iid and image["Architecture"] == "amd64", "missing local AMD64 image")
            if iid != ORIGINAL[role]:
                require(image["Config"]["Labels"]["org.constella.chain"] == CHAIN, "wrong image chain")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "action",
        choices=["preflight", "index", "discoveries", "peers", "undo-peers", "undo-discoveries", "status"],
    )
    args = parser.parse_args()
    action = args.action
    if action == "status":
        print(compose(0, "ps"))
        return
    undo = action.startswith("undo-")
    before, after = {
        "discoveries": (0, 1),
        "peers": (1, 2),
        "undo-peers": (2, 1),
        "undo-discoveries": (1, 0),
    }.get(action, (0, 0))
    validate(after if undo else 2)
    current = config(before)
    roles = ["explorer", "node"] if 2 in (before, after) else ["explorer"]
    preserved = {}
    for role, expected in current.items():
        if undo and role in roles:
            # Allow a failed recreate, but never overwrite a foreign image.
            matches = docker("ps", "-aq", "--filter", f"name=^/{PROJECT}-{role}-1$")
            if matches:
                require(
                    inspect(role)["Image"] in (expected["image"], config(after)[role]["image"]),
                    f"unrecognized {role} image",
                )
            continue
        c = inspect(role)
        verify_container(role, c, expected)
        if role not in roles:
            preserved[role] = c["Id"]
    if not undo:
        disk = shutil.disk_usage(docker("info", "--format", "{{.DockerRootDir}}"))
        require(disk.free >= 20 * 1024**3 and disk.used < 0.8 * disk.total, "insufficient storage reserve")
        print(json.dumps(check(LOCAL, before)))
        if action == "preflight":
            return
        sql = (HERE / "index.sql").read_bytes()
        if action != "index":
            sql = b"\\set verify_only true\n" + sql
        print(
            docker(
                "exec",
                "-i",
                preserved["postgres"],
                "psql",
                "-X",
                "-U",
                "constella",
                "-d",
                "explorer_recovery_1",
                input=sql,
            )
        )
        if action == "index":
            return
    print(
        compose(after, "up", "-d", "--no-deps", "--no-build", "--pull", "never", "--force-recreate", *roles)
    )
    for role, expected in config(after).items():
        c = inspect(role)
        verify_container(role, c, expected)
        if role in preserved:
            require(c["Id"] == preserved[role], f"{role} unexpectedly replaced")
    print(f"Containers started. Wait for recovery and verify with python3 check.py {after}.")


if __name__ == "__main__":
    main()
