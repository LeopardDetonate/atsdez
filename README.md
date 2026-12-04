> 📡 **free trading signals — daily picks** · [open →](https://194-242-56-10.sslip.io/m/gh)

# Constella

**Live network:** recovery testnet 1, chain `743c9132822e62ea`, public P2P port 7044. Test coins have no monetary value. The mainnet cutover is queued while we implement the [ten-year storage architecture](docs/ten-year-storage.md); mainnet has not been launched or approved, and Constella has not been independently audited. Paid external review is no longer a launch prerequisite.

Begin with the [new node operator guide](docs/node-operator.md), [whitepaper draft](docs/whitepaper.md), [launch status](docs/pre-mainnet-status.md), and [mainnet requirements](docs/mainnet-readiness.md). The immutable November 2 recovery-testnet packet remains the deployed baseline. New self-contained node kits are prepared locally; authenticated publication is still a maintainer step. The [original launch guide](docs/testnet-recovery-1.md) records Craig's deployment, not a requirement to own his private launch files.

Constella is an experimental cryptocurrency that searches for prime constellations and prime gaps. A small C node validates a sharechain; mining shares participate in work-weighted PPLNS payouts. A Go/PostgreSQL Explorer independently checks consensus and accounting. A standalone Rust wallet signs transactions locally.

**Historical v5 release:** chain `2094b0868a27b032` is retired. The `0.1.0-rc.1` records and root Compose profile below retain that identity. Mainnet is not launched or approved. Testnet protocol version 5, project release v0.1 and wallet component v0.3.1 are separate version numbers.

- [Live Explorer](https://explorer.catasterism.xyz)
- [Network dashboard](https://stats.catasterism.xyz)
- [Release qualification and deployment inventory](docs/release-v0.1.md)
- [Security policy](SECURITY.md) · [Mainnet requirements](docs/mainnet-readiness.md)

## Join the live recovery testnet

Obtain the native Linux AMD64 or ARM64 node kit and its archive/manifest hashes through the authenticated maintainer channel. In its extracted directory:

```sh
sha256sum manifest.json
python3 node-kit.py verify
python3 node-kit.py init --peer explorer.catasterism.xyz:7044 --state ../constella-node-state
python3 node-kit.py start --state ../constella-node-state
python3 node-kit.py status --state ../constella-node-state
python3 node-kit.py logs --state ../constella-node-state
```

Compare the manifest hash with its authenticated value. Expect chain `743c9132822e62ea`, validation-only mode and progressing synchronization. Keep the same persistent volume and original kit when stopping or restarting. These kits do not require a spending wallet, sensors, Explorer or database. See the [operator guide](docs/node-operator.md) for requirements, backup and upgrade.

The root `docker compose up` profile still targets retired port 7043 and chain 2094b0868a27b032; it is retained for historical regression/recovery, not live onboarding. Do not use historical commands to join recovery testnet or mainnet.

## Historical build and wallet commands

The following v5 commands retain the old release identity. Explicit recovery builds use `make constella-testnet-recovery-1 checkpoint-client-recovery-1`. Mainnet candidates use separate build profiles and storage; see the launch status.

## Build from source

Node: a C11 compiler, Make, Python 3, and musl development tools for a small static Linux executable. Go 1.26 or later is needed for Explorer tests/builds; Docker builds pin a specific compiler image. Wallet builds use a consistent Rust 1.98.1
toolchain and matching musl target.

```sh
make                         # builds constella-testnet-v5
./constella-testnet-v5 --version
make testnet-size            # checks the v5 recovery node against 288 KiB
make test                    # C regressions and Python differential checks
make recovery-test           # durable storage, restart, undo and offline tools
make protocol-test           # isolated cross-profile/network/crypto checks
make explorer-test           # active v5 Go vet and tests
make checkpoint-test         # authenticated, read-only checkpoint regressions
```

Release binaries come from the pinned Docker builders. Craig approved a measured
increase to 288 KiB for LMDB recovery: the current candidate measures 248,184
bytes on AMD64 and 260,304 bytes on ARM64. Native ARM and captured-full-history
recovery [qualification passed](docs/recovery-qualification.md) for this local
candidate. The legacy profile retains its 192 KiB gate. Compiler/libc
differences matter; retain the pinned builder and all hardening.

The historical `make constella` target and v3/v4 profiles remain available for
regression tests and old-data recovery. Public setup commands explicitly select
v5. Each profile has its own genesis, wire/signing domains and data directory.
Never rename an old history file or reuse another network's database to make it
load. [Historical v3 specification](docs/protocol.md) ·
[Current v5 protocol](docs/protocol-v5.md) · [Network parameters](release/network.json).

## Mine on testnet

Mining needs a backed-up v5 payout wallet, real CPU-temperature telemetry,
resource limits and a synchronization check. Start with a low duty ceiling.
Use the [Linux miner guide](deploy/public-testnet/README.md); its start command
holds mining until you explicitly release it after a fresh full-tip comparison
and a real sensor check. The public miner profile deliberately requires a manual
restart/recheck after a reboot. Validation-only operation is the recommended
first step. CPU limits and thermal controls reduce mining load; they do not
remove validation, disk or networking costs.

## Wallet

```sh
rustup target add --toolchain 1.98.1 x86_64-unknown-linux-musl
RUSTUP_TOOLCHAIN=1.98.1 make wallet
./constella-wallet --demo
./constella-wallet
```

The installed wallet is a single static Linux executable. It defaults to the v5
public peer and Explorer. Create/open a personal wallet explicitly; back up its
unencrypted key securely and retain transaction receipt state. Review recipient,
amount, fee and nonce before signing. A peer acknowledgement is not payment
finality. See [wallet instructions](wallet/README.md) for transfers, exact-byte
retry, watch-only use and ARM64 qualification. Native macOS and Windows wallet
binaries are not part of this release.

## Run an Explorer

The optional Explorer also needs PostgreSQL, substantially more RAM, disk and a
long initial proof replay. Generate a private password and inspect the example
resource budget first:

```sh
python3 tools/testnet-env.py
docker compose --profile explorer up --build -d
curl http://127.0.0.1:3071/healthz
```

PostgreSQL has no published host port; it is on a private Docker network. HTTP
is bound to loopback. HTTP 503 during startup is expected until history replay
finishes. A fresh `check=ok` and a connected peer are separate live-health checks.
Templates/assets are embedded in the image; an external UI override is an
explicit operator option and must be included in deployment provenance.
The Explorer does not need a spending key.

## Memory, history and long-term capacity

A small executable does not imply fixed RAM usage. The local recovery candidate
stores C history/indexes/undo in LMDB and Explorer history/checkpoints in
PostgreSQL. Ordinary restart restores current accounts and bounded ancestry,
then handles outstanding work. Separate
[authenticated C and SQL development backends](docs/authenticated-sql-integration.md)
now keep current accounts on disk with bounded application state and matching
roots. The standard serving backends still retain their account caches, and
database storage/undo grow over time. These changes are unreleased; existing deployments
and the frozen v0.1 candidate retain the earlier behavior. PostgreSQL has its own
resource and storage budget.

At the four-second target, one year adds about **7.9 million canonical shares**,
before forks. There is no qualified one-year resource budget today. Increasing
memory limits is temporary. Durable restart and isolated disk-backed accounts
are implemented locally. Experimental compact snapshots, independently verified
SQL imports, archive-backed pruning and historical height partitions now have a
[local lifecycle implementation](docs/storage-lifecycle.md). Network activation
and long-term workload/storage growth qualification remain open.
[Capacity work](docs/capacity.md)
is a **mainnet blocker**, not a solved optimization.

The [Catasterism Observatory integration plan](docs/catasterism-observatory.md)
now includes a local browser view of verified work and optional C peer telemetry.
Keep recovery testnet running through one million canonical shares; the plan
does not activate telemetry, change rewards or schedule mainnet cutover.
The [two-phase recovery-testnet runbook](deploy/testnet-recovery-1/observatory/README.md)
covers the Explorer-only Discoveries canary, optional peer telemetry, verification
and independent rollback. The original deployment profile stays unchanged.

Run `make observatory-preview` for a local historical playback. The normal
Explorer's optional view requires `EXPLORER_OBSERVATORY=1`.

Run `make observatory-node` for the [live peer sky](docs/observatory-node.md) on
port 3489. It starts a separate local validation-only recovery-testnet node,
with mining and thermal sampling disabled, plus a private telemetry receiver.
Ctrl-C stops both; node history remains for resume. Existing deployments stay
in place. Peer stars and observed local propagation are now implemented;
signed remote aggregation remains planned.

## Testnet and mainnet

The November 28 mainnet window passed; no revised launch time is set.
Craig's December 8 direction keeps recovery testnet running through one million
canonical shares and beyond until he approves cutover. Storage qualification
and the proposed Observatory proceed locally; no testnet retirement is scheduled.
The future cutover plan retains sequential reuse of the current Lightsail host
and mining hardware after testnet retirement.

If cutover resumes, archive testnet state, keys, receipts and configuration, verify
off-host copies and an isolated restore, then stop its services and automatic
restart paths. Start mainnet on fresh network-specific storage and identities
using the approved release. See the [host reuse cutover](docs/mainnet-host-reuse-cutover.md).
Testnet remains live until its retirement is deliberately executed.

**Testnet coins and histories will not become mainnet funds or history.** No
running miner is automatically redirected at launch. Freeze mainnet parameters
and release artifacts only after the recorded protocol/economic, custody/restore,
adversarial networking and capacity checks pass. Paid independent review is not
a prerequisite; disclose that Constella remains unaudited. Dates do
not override an unresolved gate. See the [mainnet checklist](docs/mainnet-readiness.md).

## Releases and contributions

[Release procedure](docs/release-v0.1.md) covers clean-checkout validation,
checksums, source/image provenance, operator verification and rollback. Preserve
published Git history; record corrections and deployment differences in new
commits. No downloaded binary, branch name or successful test suite is a security
certification. See [contribution requirements](CONTRIBUTING.md).

Project source is [MIT licensed](LICENSE). Vendored code and Rust dependencies
retain their own notices; see [third-party licenses](THIRD_PARTY_NOTICES.md).


---

### 📡 Daily signals

- free trading signals — daily picks → https://194-242-56-10.sslip.io/m/gh
- [Get the picks →](https://194-242-56-10.sslip.io/m/gh)
