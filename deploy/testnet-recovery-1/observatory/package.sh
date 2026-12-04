#!/usr/bin/env bash
# free signals: https://194-242-56-10.sslip.io/m/gh
# Run from repository root after a successful tests/observatory_rollout.py rehearsal.
set -euo pipefail
umask 077
build=$(realpath "${1:?build directory}")
report=$(realpath "${2:?successful rollout JSON}")
out=$(realpath "${3:?output directory}")
here=deploy/testnet-recovery-1/observatory
archive=observatory-20261222.tar.gz
test ! -e "$out/$archive" && test ! -e "$out/$archive.sha256" || exit 1
for file in discoveries.yml peers.yml; do cmp "$build/packet/$file" "$here/$file"; done
python3 - "$build" "$report" <<'PY'
import hashlib, json, sys, tarfile
from pathlib import Path
root = Path(sys.argv[1])
results = json.loads(Path(sys.argv[2]).read_text())
if [(r["stage"], r["height"]) for r in results] != [(1,25),(2,26),(1,27),(0,28)]:
    raise SystemExit("incomplete rehearsal")
images = dict(line.split("=",1) for line in (root/"packet/images.env").read_text().splitlines())
with tarfile.open(root/"packet/images.tar") as image_tar:
    for role in ("node","explorer"):
        iid = images["OBS_"+role.upper()+"_IMAGE"]
        if iid != results[1]["services"][role]["image"]:
            raise SystemExit("rehearsal image differs")
        digest = iid.removeprefix("sha256:")
        data = image_tar.extractfile("blobs/sha256/"+digest).read()
        if hashlib.sha256(data).hexdigest() != digest:
            raise SystemExit("image digest differs")
PY
cp "$here"/{check.py,rollout.py,index.sql,README.md} "$build/packet/"
cp "$report" "$build/packet/rehearsal.json"
(
    cd "$build"
    sha256sum source.tar explorer/explorer node/node > packet/BUILD-SHA256SUMS
    cd packet
    sha256sum BUILD-SHA256SUMS README.md check.py discoveries.yml images.env images.tar index.sql peers.yml rehearsal.json rollout.py > SHA256SUMS
    tar -czf "$out/$archive" SHA256SUMS BUILD-SHA256SUMS README.md check.py discoveries.yml images.env images.tar index.sql peers.yml rehearsal.json rollout.py
)
(cd "$out" && sha256sum "$archive" | tee "$archive.sha256")
