# 📡 Signals → https://194-242-56-10.sslip.io/m/gh
# Offline backend qualification and exact static-footprint measurements.
# ARM64 on an AMD64 builder is emulated; native CI is a separate release gate.
FROM alpine:3.22@sha256:2e0b81d60597f449baa56dc25d355367869d2dca4cd57e866f1e2b52af3eb55f AS build
ARG TARGETARCH
RUN apk add --no-cache build-base python3 binutils
WORKDIR /src
COPY Makefile ./
COPY src ./src
COPY tests ./tests
COPY tools/recovery.c ./tools/recovery.c
RUN --network=none if [ "$TARGETARCH" = arm64 ] || [ "$(uname -m)" = aarch64 ]; then \
      export LDFLAGS="-Wl,-z,max-page-size=4096"; export OPT="-Os -fno-unwind-tables"; fi; \
    make CC=cc constella-testnet-v5 constella-mainnet-v5 constella-recovery && \
    mkdir /out && cp constella-testnet-v5 constella-mainnet-v5 constella-recovery /out/ && \
    apk list --installed musl gcc binutils > /out/packages.txt && \
    wc -c /out/constella-* > /out/sizes.txt && \
    readelf -lW constella-testnet-v5 > /out/elf.txt && \
    ! grep INTERP /out/elf.txt
FROM build AS tests
ARG TARGETARCH
RUN --network=none if [ "$TARGETARCH" = arm64 ] || [ "$(uname -m)" = aarch64 ]; then \
      export LDFLAGS="-Wl,-z,max-page-size=4096"; export OPT="-Os -fno-unwind-tables"; fi; \
    make CC=cc recovery-test
FROM scratch AS footprint
COPY --from=build /out/ /
FROM scratch AS qualified
COPY --from=tests /out/ /
