# 📡 Signals → https://194-242-56-10.sslip.io/m/gh
CC      ?= cc
ifeq ($(origin CC),default)
CC      := $(shell command -v musl-gcc 2>/dev/null || echo cc)
endif
OPT     ?= -Os
CFLAGS  += -std=c11 $(OPT) -Wall -Wextra -D_GNU_SOURCE -pthread \
           -flto -ffunction-sections -fdata-sections -fno-asynchronous-unwind-tables \
           -fstack-protector-strong -D_FORTIFY_SOURCE=2
LDFLAGS += -static -flto -pthread -Wl,--gc-sections,-z,relro,-z,now,-z,noexecstack -s -lm
SIZE_MAX_BYTES ?= 196608
# Approved LMDB recovery budget, measured with the pinned builder: AMD64
# 248184 bytes, ARM64 260304 bytes. Keep the legacy profile's gate separate.
V5_SIZE_MAX_BYTES ?= 294912

CORE := src/blake2b.c src/bn.c src/share.c src/science.c src/tx.c src/wallet.c src/sieve.c src/throttle.c \
        src/miner.c src/chain.c src/ledger.c src/mempool.c src/resolve.c src/net.c src/util.c src/addr.c src/observe.c src/vendor/monocypher.c
APP  := src/node.c src/cli.c src/main.c
RECOVERY_CORE := src/recovery.c src/vendor/lmdb/mdb.c src/vendor/lmdb/midl.c

all: testnet

# Public entry points select the running v5 testnet explicitly. The historical
# `constella` target remains available to the v3 regression fixtures.
testnet: constella-testnet-v5

testnet-size: constella-testnet-v5
	@sz=$$(stat -c %s constella-testnet-v5); echo "v5 node: $$sz bytes (limit $(V5_SIZE_MAX_BYTES))"; test $$sz -le $(V5_SIZE_MAX_BYTES)

mainnet-size: constella-mainnet-v5
	@sz=$$(stat -c %s constella-mainnet-v5); echo "v5 candidate: $$sz bytes (limit $(V5_SIZE_MAX_BYTES))"; test $$sz -le $(V5_SIZE_MAX_BYTES)

v5-size-limit:
	@printf '%s\n' '$(V5_SIZE_MAX_BYTES)'

release-check:
	python3 -B tools/release-check.py

release-test: testnet test recovery-test explorer-test checkpoint-test
	python3 -B -m unittest discover -s tests -p test_release.py -v

constella: $(CORE) $(APP) src/*.h
	$(CC) $(CFLAGS) -o $@ $(CORE) $(APP) $(LDFLAGS)

fast:
	$(MAKE) -B constella OPT="-O2"

test_constella: $(CORE) src/node.c tests/test.c src/*.h
	$(CC) $(CFLAGS) -Isrc -o $@ $(CORE) src/node.c tests/test.c $(LDFLAGS)

thermal_sim: src/throttle.c src/util.c tests/thermal_sim.c src/throttle.h
	$(CC) $(CFLAGS) -Isrc -o $@ src/throttle.c src/util.c tests/thermal_sim.c $(LDFLAGS)

gate_snapshot: $(CORE) tests/gate_snapshot.c src/*.h
	$(CC) $(CFLAGS) -Isrc -o $@ $(CORE) tests/gate_snapshot.c $(LDFLAGS)

gate-test: gate_snapshot
	python3 tests/test_gate_snapshot.py

checkpoint-client: deploy/monitoring/checkpoint-client

deploy/monitoring/checkpoint-client: $(CORE) deploy/monitoring/checkpoint_client.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -Isrc -o deploy/monitoring/checkpoint-client $(CORE) deploy/monitoring/checkpoint_client.c $(LDFLAGS)

checkpoint-fixture: deploy/monitoring/checkpoint-fixture

deploy/monitoring/checkpoint-fixture: $(CORE) deploy/monitoring/checkpoint_fixture.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -Isrc -o deploy/monitoring/checkpoint-fixture $(CORE) deploy/monitoring/checkpoint_fixture.c $(LDFLAGS)

checkpoint-test: checkpoint-client checkpoint-fixture constella-testnet-v5
	python3 -B deploy/monitoring/test_checkpoint.py

test_chain_storage: $(CORE) tests/test_chain_storage.c src/*.h
	$(CC) $(CFLAGS) -Isrc -o $@ $(filter-out src/chain.c,$(CORE)) tests/test_chain_storage.c $(LDFLAGS)

storage-test: test_chain_storage
	./test_chain_storage

test_ledger_incremental: $(CORE) tests/test_ledger_incremental.c src/*.h
	$(CC) $(CFLAGS) -Isrc -o $@ $(filter-out src/chain.c src/ledger.c src/miner.c,$(CORE)) tests/test_ledger_incremental.c $(LDFLAGS)

ledger-test: test_ledger_incremental
	./test_ledger_incremental

# Recovery backend qualification is independent of legacy protocol fixtures.
test_recovery_store: src/recovery.c src/recovery.h tests/test_recovery_store.c src/vendor/lmdb/mdb.c src/vendor/lmdb/midl.c src/vendor/lmdb/lmdb.h src/vendor/lmdb/midl.h
	$(CC) $(CFLAGS) -DCONSTELLA_RECOVERY=1 -Isrc -o $@ src/recovery.c tests/test_recovery_store.c src/tx.c src/blake2b.c src/util.c src/vendor/monocypher.c src/vendor/lmdb/mdb.c src/vendor/lmdb/midl.c $(LDFLAGS)

recovery-store-test: test_recovery_store
	./test_recovery_store

test_recovery_node: $(CORE) src/recovery.c tests/test_recovery_node.c src/*.h src/*.inc src/vendor/lmdb/mdb.c src/vendor/lmdb/midl.c
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -DCONSTELLA_RECOVERY=1 -Isrc -o $@ $(filter-out src/chain.c,$(CORE)) tests/test_recovery_node.c src/vendor/lmdb/mdb.c src/vendor/lmdb/midl.c $(LDFLAGS)

constella-recovery: $(CORE) $(RECOVERY_CORE) tools/recovery.c src/*.h src/*.inc
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -DCONSTELLA_RECOVERY=1 -Isrc -o $@ $(CORE) $(RECOVERY_CORE) tools/recovery.c $(LDFLAGS)

recovery-test: recovery-store-test test_recovery_node constella-recovery
	./test_recovery_node
	python3 -B tests/test_recovery_tool.py

recovery-audit: $(CORE) $(RECOVERY_CORE) tests/recovery_audit.c src/*.h src/*.inc
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -DCONSTELLA_RECOVERY=1 -Isrc -o $@ $(filter-out src/chain.c,$(CORE)) $(RECOVERY_CORE) tests/recovery_audit.c $(LDFLAGS)

# Optional synthetic scale probe; no proof validation, networking or database.
bench_ledger: $(CORE) tests/bench_ledger.c src/*.h
	$(CC) $(CFLAGS) -Isrc -o $@ $(filter-out src/chain.c,$(CORE)) tests/bench_ledger.c $(LDFLAGS)

unit: constella test_constella thermal_sim
	CONSTELLA_CI=1 ./test_constella
	./thermal_sim

test_peer_budget: $(CORE) tests/test_peer_budget.c src/*.h
	$(CC) $(CFLAGS) -Isrc -o $@ $(filter-out src/net.c src/resolve.c,$(CORE)) tests/test_peer_budget.c $(LDFLAGS)

peer-test: test_peer_budget
	./test_peer_budget

test_node_work: $(CORE) src/node.c tests/test_node_work.c src/*.h
	$(CC) $(CFLAGS) -Isrc -o $@ $(filter-out src/miner.c,$(CORE)) tests/test_node_work.c $(LDFLAGS)

node-work-test: test_node_work
	./test_node_work

validator-test: constella
	python3 -B tests/test_validator.py

test: unit gate-test storage-test ledger-test peer-test node-work-test validator-test
	python3 tests/crosscheck.py ./test_constella

size: constella
	@sz=$$(stat -c %s constella); echo "constella: $$sz bytes (limit $(SIZE_MAX_BYTES))"; \
	test $$sz -le $(SIZE_MAX_BYTES) || { echo "SIZE GATE FAILED"; exit 1; }

EXPLORER_TAGS ?= protocolv5
VCS_REF ?= $(shell git rev-parse --verify HEAD 2>/dev/null || echo unknown)

# Local, verified historical playback. No DB, keys, mining or P2P connection.
.PHONY: observatory-preview
observatory-preview:
	cd explorer && go run -mod=vendor -tags "protocolv5 recoverytestnet" ./cmd/explorer --observatory-replay ../tests/fixtures/sync-fork.testnet-recovery-1

.PHONY: observatory-node
observatory-node: constella-testnet-recovery-1-observe constella-observatory
	python3 tools/observatory-node.py

constella-observatory: $(shell rg --files explorer -g '*.go' -g '*.html' -g '*.css' -g '*.js' -g 'go.mod' -g 'go.sum')
	cd explorer && go build -mod=vendor -tags "protocolv5 recoverytestnet" -o ../$@ ./cmd/explorer

explorer-test:
# -count=1 is load-bearing, not caution. params_test.go is the C/Go drift
# guard and it reads src/params.h and src/science.h with os.ReadFile at
# runtime. Go's test cache tracks source, flags and env - not files a test
# opens itself - so after a C-only header edit the cache serves the old
# PASS and the guard reports success on a divergence it never looked at.
	cd explorer && CONSTELLA_CI=1 go vet -mod=vendor -tags "$(EXPLORER_TAGS)" ./... && CONSTELLA_CI=1 go test -count=1 -mod=vendor -tags "$(EXPLORER_TAGS)" ./...

explorer:
	cd explorer && CGO_ENABLED=0 go build -mod=vendor -tags "$(EXPLORER_TAGS)" -trimpath -ldflags="-s -w -X main.revision=$(VCS_REF)" -o ../constella-explorer ./cmd/explorer

# Explicit opt-in candidates. Never overwrite the existing testnet executables.
constella-testnet-v4: $(CORE) $(APP) src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=1 -o $@ $(CORE) $(APP) $(LDFLAGS)

constella-mainnet-v4: $(CORE) $(APP) src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=2 -o $@ $(CORE) $(APP) $(LDFLAGS)

protocol-test:
	python3 -B tests/test_network_profiles.py

constella-testnet-v5: $(CORE) $(APP) $(RECOVERY_CORE) src/*.h src/*.inc
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -DCONSTELLA_RECOVERY=1 -o $@ $(CORE) $(RECOVERY_CORE) $(APP) $(LDFLAGS)

constella-mainnet-v5: $(CORE) $(APP) $(RECOVERY_CORE) src/*.h src/*.inc
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=4 -DCONSTELLA_RECOVERY=1 -o $@ $(CORE) $(RECOVERY_CORE) $(APP) $(LDFLAGS)

candidate-build: constella-testnet-v5 constella-mainnet-v5
	cd explorer && CGO_ENABLED=0 go build -mod=vendor -tags protocolv5 -trimpath -ldflags="-s -w" -o ../constella-explorer-testnet-v5 ./cmd/explorer
	cd explorer && CGO_ENABLED=0 go build -mod=vendor -tags protocolv5,mainnet -trimpath -ldflags="-s -w" -o ../constella-explorer-mainnet-v5 ./cmd/explorer
	@for binary in constella-testnet-v5 constella-mainnet-v5; do \
	  sz=$$(stat -c %s $$binary); echo "$$binary: $$sz bytes (limit $(V5_SIZE_MAX_BYTES))"; \
	  test $$sz -le $(V5_SIZE_MAX_BYTES) || exit 1; done

# Standalone TUI backend: always v5, never changes the default node profile.
constella-wallet-core: $(CORE) wallet/backend.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -Isrc -o $@ $(CORE) wallet/backend.c $(LDFLAGS)

# Release wallet: one static musl executable. Override WALLET_TARGET for a native dev build.
WALLET_TARGET ?= x86_64-unknown-linux-musl
WALLET_LINKER ?= musl-gcc
WALLET_RUSTC ?= rustc
WALLET_RUSTFLAGS ?= -C target-feature=+crt-static -C relocation-model=static
WALLET_BIN = wallet/target/$(WALLET_TARGET)/release/constella-wallet

ifeq ($(WALLET_TARGET),aarch64-unknown-linux-musl)
WALLET_BUILD_ENV = CC_aarch64_unknown_linux_musl="$(WALLET_LINKER)" CARGO_TARGET_AARCH64_UNKNOWN_LINUX_MUSL_LINKER="$(WALLET_LINKER)" CARGO_TARGET_AARCH64_UNKNOWN_LINUX_MUSL_RUSTFLAGS="$(WALLET_RUSTFLAGS)"
else ifeq ($(WALLET_TARGET),x86_64-unknown-linux-musl)
WALLET_BUILD_ENV = CC_x86_64_unknown_linux_musl="$(WALLET_LINKER)" CARGO_TARGET_X86_64_UNKNOWN_LINUX_MUSL_LINKER="$(WALLET_LINKER)" CARGO_TARGET_X86_64_UNKNOWN_LINUX_MUSL_RUSTFLAGS="$(WALLET_RUSTFLAGS)"
endif

wallet:
	RUSTC="$(WALLET_RUSTC)" $(WALLET_BUILD_ENV) cargo build --manifest-path wallet/Cargo.toml --locked --release --target $(WALLET_TARGET)
	@case "$(WALLET_TARGET)" in *-musl) sh wallet/check-static.sh "$(WALLET_BIN)";; esac
	@echo "Run ./constella-wallet (or --demo for an offline preview)"

# Migration checkpoint: Rust UI plus the external C JSON backend.
wallet-stage1: constella-wallet-core
	cargo build --manifest-path wallet/Cargo.toml --locked --release --no-default-features
	@echo "Run wallet/target/release/constella-wallet --backend ./constella-wallet-core"

wallet/tests/peer-test: $(CORE) wallet/tests/peer.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -Isrc -o $@ $(CORE) wallet/tests/peer.c $(LDFLAGS)

wallet/tests/chain-test: $(CORE) wallet/tests/chain.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -Isrc -o $@ $(CORE) wallet/tests/chain.c $(LDFLAGS)

wallet-test: wallet constella-wallet-core constella-testnet-v5 wallet/tests/peer-test wallet/tests/chain-test
	cargo fmt --manifest-path wallet/Cargo.toml --check
	cargo clippy --manifest-path wallet/Cargo.toml --locked --all-targets -- -D warnings
	cargo test --manifest-path wallet/Cargo.toml --locked
	CONSTELLA_WALLET_TEST_BINARY="$(abspath $(WALLET_BIN))" CONSTELLA_WALLET_TEST_CORE="$(abspath wallet/tests/embedded-core)" cargo test --manifest-path wallet/Cargo.toml --locked real_core_lost_ack -- --ignored
	CONSTELLA_WALLET_TEST_BINARY="$(abspath $(WALLET_BIN))" CONSTELLA_WALLET_TEST_CORE="$(abspath wallet/tests/embedded-core)" python3 -B -m unittest discover -s wallet/tests -v

# Explicit Docker integration: creates and removes only unique disposable fixtures.
wallet-mining-test: wallet wallet/tests/peer-test
	CONSTELLA_WALLET_TEST_BINARY="$(abspath $(WALLET_BIN))" python3 -B wallet/tests/mining_docker.py

PREFIX ?= $(HOME)/.local
wallet-install: wallet
	install -d $(DESTDIR)$(PREFIX)/bin
	install -m 755 $(WALLET_BIN) $(DESTDIR)$(PREFIX)/bin/constella-wallet

clean:
	rm -f constella test_constella thermal_sim constella-explorer gate_snapshot test_chain_storage bench_ledger test_peer_budget test_recovery_store test_recovery_node constella-recovery recovery-audit test_state_tree bench_state_tree test_ledger_disk constella-state-dev constella-state-dev-mainnet disk-ledger-audit-mainnet constella-state-explorer-dev constella-state-explorer-dev-mainnet \
	  constella-testnet-v4 constella-mainnet-v4 constella-explorer-testnet-v4 constella-explorer-mainnet-v4 test_node_work test_ledger_incremental constella-testnet-v5 constella-mainnet-v5 constella-explorer-testnet-v5 constella-explorer-mainnet-v5 constella-wallet-core wallet/tests/peer-test wallet/tests/chain-test

.PHONY: all testnet testnet-size mainnet-size v5-size-limit release-check release-test fast unit test size explorer explorer-test gate-test storage-test ledger-test recovery-store-test recovery-test clean protocol-test candidate-build peer-test node-work-test validator-test wallet wallet-stage1 wallet-test wallet-mining-test wallet-install

# Fresh recovery testnet, deliberately separate from historical v5 artifacts.
constella-testnet-recovery-1: $(CORE) $(APP) $(RECOVERY_CORE) src/*.h src/*.inc
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=5 -DCONSTELLA_RECOVERY=1 -o $@ $(CORE) $(RECOVERY_CORE) $(APP) $(LDFLAGS)

constella-recovery-testnet-1: $(CORE) $(RECOVERY_CORE) tools/recovery.c src/*.h src/*.inc
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=5 -DCONSTELLA_RECOVERY=1 -Isrc -o $@ $(CORE) $(RECOVERY_CORE) tools/recovery.c $(LDFLAGS)

recovery-testnet-size: constella-testnet-recovery-1
	@sz=$$(stat -c %s $<); echo "recovery testnet: $$sz bytes (limit $(V5_SIZE_MAX_BYTES))"; test $$sz -le $(V5_SIZE_MAX_BYTES)

# Explicit instrumented candidate; normal and frozen node binaries are separate.
constella-testnet-recovery-1-observe: $(CORE) $(APP) $(RECOVERY_CORE) src/*.h src/*.inc
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=5 -DCONSTELLA_RECOVERY=1 -DCONSTELLA_OBSERVE=1 -o $@ $(CORE) $(RECOVERY_CORE) $(APP) $(LDFLAGS)

.PHONY: observatory-node-size
observatory-node-size: constella-testnet-recovery-1-observe
	@sz=$$(stat -c %s $<); echo "observed recovery node: $$sz bytes (limit $(V5_SIZE_MAX_BYTES))"; test $$sz -le $(V5_SIZE_MAX_BYTES)

tests/observe-probe: $(CORE) src/node.c tests/observe_probe.c tests/network_probe.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=5 -Isrc -o $@ $(filter-out src/chain.c,$(CORE)) src/node.c tests/observe_probe.c $(LDFLAGS)

test_observe: $(CORE) tests/test_observe.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=5 -DCONSTELLA_OBSERVE=1 -Isrc -o $@ $(CORE) tests/test_observe.c $(LDFLAGS)

test_observe_network: $(CORE) tests/test_observe_network.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=5 -DCONSTELLA_OBSERVE=1 -Isrc -o $@ $(filter-out src/net.c,$(CORE)) tests/test_observe_network.c $(LDFLAGS)

.PHONY: observatory-test
observatory-test: test_observe test_observe_network constella-testnet-recovery-1-observe constella-observatory tests/observe-probe
	./test_observe
	./test_observe_network
	python3 tests/test_observatory_mesh.py

recovery-testnet-wallet:
	RUSTC="$(WALLET_RUSTC)" $(WALLET_BUILD_ENV) CARGO_TARGET_DIR=target-recovery-1 cargo build --manifest-path wallet/Cargo.toml --locked --release --features recovery-testnet --target $(WALLET_TARGET)

.PHONY: recovery-testnet-size recovery-testnet-wallet

checkpoint-client-recovery-1: $(CORE) deploy/monitoring/checkpoint_client.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=5 -Isrc -o $@ $(CORE) deploy/monitoring/checkpoint_client.c $(LDFLAGS)

# Mainnet prelaunch tools never overwrite testnet binaries or wallet build output.
constella-recovery-mainnet-v5: $(CORE) $(RECOVERY_CORE) tools/recovery.c src/*.h src/*.inc
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=4 -DCONSTELLA_RECOVERY=1 -Isrc -o $@ $(CORE) $(RECOVERY_CORE) tools/recovery.c $(LDFLAGS)

checkpoint-client-mainnet-v5: $(CORE) deploy/monitoring/checkpoint_client.c src/*.h
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=4 -Isrc -o $@ $(CORE) deploy/monitoring/checkpoint_client.c $(LDFLAGS)

mainnet-wallet:
	RUSTC="$(WALLET_RUSTC)" $(WALLET_BUILD_ENV) CARGO_TARGET_DIR="$(CURDIR)/wallet/target-mainnet" cargo build --manifest-path wallet/Cargo.toml --locked --release --features mainnet --target $(WALLET_TARGET)
	sh wallet/check-static.sh "wallet/target-mainnet/$(WALLET_TARGET)/release/constella-wallet"
	"wallet/target-mainnet/$(WALLET_TARGET)/release/constella-wallet" --profile

.PHONY: mainnet-wallet

# Ten-year storage development is isolated from every live/candidate profile.
test_state_tree: src/state_tree.c src/state_tree.h src/state_lmdb.c src/state_lmdb.h src/state_commitment.c src/state_commitment.h tests/state_tree_driver.c src/blake2b.c src/vendor/monocypher.c src/vendor/lmdb/mdb.c src/vendor/lmdb/midl.c
	$(CC) $(CFLAGS) -Isrc -o $@ src/state_tree.c src/state_lmdb.c src/state_commitment.c src/blake2b.c src/vendor/monocypher.c src/vendor/lmdb/mdb.c src/vendor/lmdb/midl.c tests/state_tree_driver.c $(LDFLAGS)

state-tree-c-test: test_state_tree
	python3 -B tests/test_state_tree.py -v

state-tree-test: state-tree-c-test
	cd explorer && go test -mod=vendor -race -count=1 ./internal/statetree

.PHONY: state-tree-c-test state-tree-test

bench_state_tree: src/state_tree.c src/state_tree.h src/state_lmdb.c src/state_lmdb.h src/state_commitment.c src/state_commitment.h tests/bench_state_tree.c src/blake2b.c src/vendor/monocypher.c src/vendor/lmdb/mdb.c src/vendor/lmdb/midl.c
	$(CC) $(CFLAGS) -Isrc -o $@ src/state_tree.c src/state_lmdb.c src/state_commitment.c src/blake2b.c src/vendor/monocypher.c src/vendor/lmdb/mdb.c src/vendor/lmdb/midl.c tests/bench_state_tree.c $(LDFLAGS)

test_ledger_disk: $(CORE) $(RECOVERY_CORE) src/*.h src/*.inc tests/test_ledger_disk.c tests/ledger_reference.c tests/fixtures/ledger-v5-before-owned.c src/state_tree.c src/state_commitment.c src/cold_store.c src/state_snapshot.c
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -DCONSTELLA_RECOVERY=1 -DCONSTELLA_STATE_LEDGER=1 -Isrc -o $@ $(filter-out src/chain.c src/ledger.c,$(CORE)) $(RECOVERY_CORE) src/state_tree.c src/state_commitment.c src/cold_store.c src/state_snapshot.c tests/test_ledger_disk.c tests/ledger_reference.c $(LDFLAGS)

disk-ledger-test: test_ledger_disk constella-state-dev constella-state-dev-mainnet
	./test_ledger_disk
	python3 -B tests/test_state_validator.py -v

.PHONY: disk-ledger-test

# Requires an explicitly selected disposable Postgres fixture. The normal
# Explorer/node entry points never select this experimental SQL backend.
state-sql-test:
	@test -n "$$EXPLORER_TEST_DB" || { echo 'EXPLORER_TEST_DB must name a disposable test database' >&2; exit 1; }
	cd explorer && go test -mod=vendor -race -count=1 -tags protocolv5 ./internal/consensus ./internal/statetree ./cmd/state-explorer
	cd explorer && go test -mod=vendor -race -count=1 -tags protocolv5 ./internal/store -run '^TestAuthenticatedSQL'

state-sql-dev:
	cd explorer && go build -mod=vendor -tags protocolv5 -o ../constella-state-explorer-dev ./cmd/state-explorer

state-sql-dev-mainnet:
	cd explorer && go build -mod=vendor -tags protocolv5,mainnet -o ../constella-state-explorer-dev-mainnet ./cmd/state-explorer

# Lifecycle SQL tests use a disposable database, never an existing Explorer.
state-lifecycle-test: disk-ledger-test
	@test -n "$$EXPLORER_TEST_DB" || { echo 'EXPLORER_TEST_DB must name a disposable test database' >&2; exit 1; }
	cd explorer && go test -mod=vendor -race -count=1 -tags protocolv5 ./internal/storagepack
	cd explorer && go test -mod=vendor -race -count=1 -tags protocolv5 ./internal/store -run '^Test(Snapshot|Partition|Archive)'
	cd explorer && go test -mod=vendor -race -count=1 -tags protocolv5 ./internal/web -run '^TestArchivedCoverage'

.PHONY: state-sql-test state-sql-dev state-sql-dev-mainnet state-lifecycle-test

# Offline only: no node main loop, P2P listener, miner or wallet commands.
constella-state-dev: $(CORE) $(RECOVERY_CORE) src/*.h src/*.inc src/state_tree.c src/state_lmdb.c src/state_commitment.c tools/state-validator.c src/cold_store.c src/state_snapshot.c
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=3 -DCONSTELLA_RECOVERY=1 -DCONSTELLA_STATE_LEDGER=1 -Isrc -o $@ $(CORE) $(RECOVERY_CORE) src/state_tree.c src/state_lmdb.c src/state_commitment.c src/cold_store.c src/state_snapshot.c tools/state-validator.c $(LDFLAGS)

constella-state-dev-mainnet: $(CORE) $(RECOVERY_CORE) src/*.h src/*.inc src/state_tree.c src/state_lmdb.c src/state_commitment.c tools/state-validator.c src/cold_store.c src/state_snapshot.c
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=4 -DCONSTELLA_RECOVERY=1 -DCONSTELLA_STATE_LEDGER=1 -Isrc -o $@ $(CORE) $(RECOVERY_CORE) src/state_tree.c src/state_lmdb.c src/state_commitment.c src/cold_store.c src/state_snapshot.c tools/state-validator.c $(LDFLAGS)

disk-ledger-audit-mainnet: $(CORE) $(RECOVERY_CORE) src/*.h src/*.inc src/state_tree.c src/state_lmdb.c src/state_commitment.c tests/disk_ledger_audit.c tests/ledger_reference.c tests/fixtures/ledger-v5-before-owned.c src/cold_store.c src/state_snapshot.c
	$(CC) $(CFLAGS) -DCONSTELLA_NETWORK=4 -DCONSTELLA_RECOVERY=1 -DCONSTELLA_STATE_LEDGER=1 -Isrc -o $@ $(CORE) $(RECOVERY_CORE) src/state_tree.c src/state_lmdb.c src/state_commitment.c src/cold_store.c src/state_snapshot.c tests/disk_ledger_audit.c tests/ledger_reference.c $(LDFLAGS)
