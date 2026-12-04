#!/usr/bin/env bash
# 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
# Run from repo root on Linux AMD64. Offline, disposable source tree and local Docker only.
set -euo pipefail
umask 077
[[ $(uname -sm) == 'Linux x86_64' ]]
out=$(realpath -m "${1:?new local build directory}")
mkdir "$out"
here=deploy/testnet-recovery-1/observatory
src="$out/src"
mkdir "$src" "$out/packet"
git ls-files -z -- src explorer tests tools/recovery.c third_party Makefile LICENSE THIRD_PARTY_NOTICES.md |
    tar --null --no-recursion -T - -cf "$out/source.tar"
tar xf "$out/source.tar" -C "$src"
rev=$(sha256sum "$out/source.tar" | cut -c1-16)
export GOFLAGS=-buildvcs=false CONSTELLA_CI=1
docker_local() { docker --host unix:///var/run/docker.sock "$@"; }
(
    cd "$src/explorer"
    CGO_ENABLED=0 go test -count=1 -mod=vendor -tags protocolv5,recoverytestnet ./...
    CGO_ENABLED=0 go build -trimpath -mod=vendor -tags protocolv5,recoverytestnet \
        -ldflags="-s -w -X main.revision=observatory-$rev" -o ../explorer-bin ./cmd/explorer
    ../explorer-bin --check-ui internal/web
)
make -C "$src" -j2 CC=musl-gcc observatory-test observatory-node-size
for role in explorer node; do
    ctx="$out/$role"
    mkdir -p "$ctx/licenses"
    cp "$src"/{LICENSE,THIRD_PARTY_NOTICES.md} "$ctx/licenses/"
    if [[ $role == explorer ]]; then
        cp "$src/explorer-bin" "$ctx/$role"
        cp -r "$src/third_party/runtime/go" "$ctx/licenses/go"
        for lib in filippo.io/edwards25519 github.com/lib/pq golang.org/x/{crypto,sys}; do
            mkdir -p "$ctx/licenses/$lib"
            cp "$src/explorer/vendor/$lib"/LICENSE* "$ctx/licenses/$lib/"
        done
        cp "$src/explorer/vendor/golang.org/x/crypto/PATENTS" "$ctx/licenses/golang.org/x/crypto/"
        cp "$src/explorer/vendor/golang.org/x/sys/PATENTS" "$ctx/licenses/golang.org/x/sys/"
    else
        cp "$src/constella-testnet-recovery-1-observe" "$ctx/$role"
        cp -r "$src"/third_party/runtime/{musl,gcc} "$ctx/licenses/"
        cp "$src/src/vendor/MONOCYPHER-LICENCE.md" "$src/third_party/lmdb/NOTICE" "$ctx/licenses/"
        cp "$src/src/vendor/lmdb/LICENSE" "$ctx/licenses/LMDB-LICENSE"
    fi
    cat > "$ctx/Dockerfile" <<IMAGE
FROM scratch
COPY licenses /licenses
COPY $role /$role
LABEL org.constella.chain="743c9132822e62ea" org.constella.observatory="$rev"
ENTRYPOINT ["/$role"]
IMAGE
    docker_local build --network none --pull=false --iidfile "$out/$role.id" -t "constella-observatory-$role:$rev" "$ctx"
    docker_local run --rm --network none --pull never "$(cat "$out/$role.id")" --version |
        grep 'protocol=5 network=testnet chain=743c9132822e62ea'
    sha256sum "$ctx/$role"
done
docker_local save -o "$out/packet/images.tar" "$(cat "$out/explorer.id")" "$(cat "$out/node.id")"
printf 'OBS_EXPLORER_IMAGE=%s\nOBS_NODE_IMAGE=%s\n' "$(cat "$out/explorer.id")" "$(cat "$out/node.id")" > "$out/packet/images.env"
cp "$here"/{discoveries,peers}.yml "$out/packet/"
