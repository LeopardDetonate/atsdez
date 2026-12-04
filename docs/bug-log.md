# Bug Log

This is the running correctness log for the early testnet implementation.
Confirmed bugs are fixed only when the code and a regression check both pass.
Design limitations are recorded separately so they are not mistaken for
unverified defects.

## Confirmed Bugs

### BUG-001: Timestamp values can diverge between C and Go

- Severity: high
- Area: share validation and retargeting
- Reproduction: submit a share with a timestamp at or above `2^63`.
- Cause: C casts the untrusted `uint64_t` timestamp to `int64_t` before the
  future check and retarget subtraction. The cast can bypass the future check
  and signed arithmetic can diverge from the Go mirror.
- Status: fixed; C and Go reject values at or above `2^63`, and regression
  coverage exercises the boundary.

### BUG-002: Explorer omits the main proof-of-work offset bound

- Severity: high
- Area: explorer consensus mirror
- Reproduction: a tuple at `k >= K_MAX` is rejected by the node but can pass
  the explorer's candidate and tuple checks.
- Cause: the Go chain validates the candidate without checking `Share.K`.
- Status: fixed; the Go mirror now checks `K_MAX` before candidate creation.

### BUG-003: Same-epoch science claims survive an anchor-changing reorg

- Severity: high
- Area: miner job invalidation
- Reproduction: switch to a fork within the same science epoch but with a
  different epoch anchor.
- Cause: the miner refreshes its science region only when the epoch number
  changes, not when the anchor changes.
- Status: fixed; the miner compares both epoch and anchor.

### BUG-004: Science claims can be lost during a reorg

- Severity: medium
- Area: miner claim pool
- Reproduction: land a local claim on a side branch, then make another fork
  the best chain.
- Cause: accepted claims are removed from the local pool before the branch is
  known to be permanent, and reorg recovery only restores transactions.
- Status: fixed; side-branch claims are recovered and revalidated.

### BUG-005: Accepted shares do not verify durable persistence

- Severity: medium
- Area: sharechain storage
- Reproduction: inject a short write, `fflush()` error, or power loss after a
  share is accepted.
- Cause: `fwrite()` and `fflush()` results are ignored and no `fsync()` is done.
- Status: fixed; accepted records are flushed and synced before acceptance
  returns.

### BUG-006: Orphan storage can be filled without proof-of-work

- Severity: medium
- Area: P2P resource control
- Reproduction: send up to the orphan cap of syntactically valid shares with
  random parents and invalid work.
- Cause: unknown-parent messages are stored before `share_verify()` runs.
- Status: fixed; both node and explorer validate orphan work and bound orphan
  memory.

### BUG-007: Ledger allocation failures are treated as valid zero effects

- Severity: medium
- Area: ledger replay
- Reproduction: force account/index allocation failure during replay.
- Cause: account creation, credits, and `ledger_build()` return values are
  ignored by callers.
- Status: fixed; allocation and arithmetic failures now abort replay rather
  than silently changing state.

### BUG-008: Consensus accounting arithmetic can wrap

- Severity: medium today, high at long-run limits
- Area: balances, escrow, release, cumulative work
- Reproduction: drive an account, escrow, or cumulative work total close to
  `UINT64_MAX`.
- Cause: several additions and the science release multiply are unchecked.
- Status: fixed; additions, release multiplication, and cumulative work are
  checked or saturated consistently.

### BUG-009: Explorer state failures clear the retry flag

- Severity: medium
- Area: explorer persistence
- Reproduction: make Postgres unavailable during `ApplyState()`.
- Cause: `Indexer.flush()` clears `dirty` before the write succeeds, so no
  later flush retries unless another share arrives.
- Status: fixed; failed raw inserts remain queued and derived-state failures
  leave the dirty flag set.

### BUG-010: Protocol documentation gave the wrong PoW seed range

- Severity: medium
- Area: protocol specification
- Reproduction: compare the old Work section's `header[0..84]` statement with
  `share_seed()`, which hashes the first 116 bytes.
- Cause: the documentation described a seed that excluded `tx_root`, even
  though the implementation and later share-layout text include it.
- Status: fixed

### BUG-011: Explorer could reach an unbounded candidate shift

- Severity: high
- Area: explorer input validation
- Reproduction: submit a share with `bits=0` or another out-of-range value.
- Cause: the explorer derived a candidate before applying the C node's
  `BITS_MIN..BITS_MAX` guard; Go's shift could allocate or panic.
- Status: fixed; the range check precedes candidate derivation.

### BUG-012: Explorer can lose raw-share persistence after a database error

- Severity: medium
- Area: explorer persistence
- Reproduction: fail `InsertShares()` after the chain accepts a share, then
  keep the node running without another share event.
- Cause: the in-memory chain advanced while the failed insert was not queued
  for retry; a later derived-state flush could run against missing raw rows.
- Status: fixed; failed raw inserts remain queued for retry.

### BUG-013: Amount parsing could overflow at the uint64 boundary

- Severity: medium
- Area: wallet CLI
- Reproduction: parse an amount near `UINT64_MAX` in coin units.
- Cause: the decimal whole-part guard did not validate the final
  `whole * COIN + fractional` operation.
- Status: fixed; the final whole-unit multiplication is checked.

### BUG-014: Malformed temperature text was treated as a valid 0 C sample

- Severity: medium
- Area: thermal safety
- Reproduction: make a selected sensor file contain non-numeric text.
- Cause: `atoi()` returned zero, causing the controller to run instead of
  entering the sensor-failure stop state.
- Status: fixed; malformed sensor text enters the fail-safe stop state.

### BUG-015: Explorer health and statistics hid database failures

- Severity: medium
- Area: explorer operations
- Reproduction: make a metadata or statistics query fail while the HTTP
  process remains alive.
- Cause: `Stats()` ignored scan/query errors and `/healthz` always returned
  success.
- Status: fixed; query errors propagate and health checks the database.

### BUG-016: Explorer frame writes could silently truncate

- Severity: medium
- Area: explorer P2P transport
- Reproduction: use a writer that accepts fewer bytes than requested.
- Cause: `WriteFrame()` assumed one `io.Writer.Write()` completed the frame.
- Status: fixed; writes loop until complete, reject oversized payloads, and
  have a short-writer regression test.

### BUG-017: Explorer orphan storage was unbounded

- Severity: medium
- Area: explorer P2P resource control
- Reproduction: send valid-work shares with many distinct unknown parents.
- Cause: the Go mirror had no orphan count or byte budget, unlike the node.
- Status: fixed; the explorer uses the node's 16 MiB/16384-entry bounds.

### BUG-018: Transaction nonces could wrap at `UINT64_MAX`

- Severity: high at the protocol boundary
- Area: ledger and mempool accounting
- Reproduction: apply a transaction whose sender nonce is `UINT64_MAX`.
- Cause: incrementing the accepted nonce wrapped it to zero, allowing an old
  nonce to become valid again; mempool pending arithmetic also allowed nonce
  and cumulative-spend wraparound.
- Status: fixed; final-nonce transactions are skipped and pending arithmetic
  saturates/rejects, with a C regression check.

### BUG-019: A zero-byte socket send could spin forever

- Severity: medium
- Area: node P2P transport
- Reproduction: force `send()` to return zero while a transmit queue is
  non-empty.
- Cause: the flush loop treated zero as progress and retried forever.
- Status: fixed; zero-byte sends drop the peer.

### BUG-020: The wallet CLI accepted frames without checking magic

- Severity: medium
- Area: wallet CLI transport
- Reproduction: return a frame with a valid type and length but the wrong
  four-byte network magic.
- Cause: `frame_wait()` validated only the payload length and desired type.
- Status: fixed; the CLI now validates the network magic before dispatch.

### BUG-021: Miner startup failures left already-created workers running

- Severity: medium
- Area: miner lifecycle
- Reproduction: make a later `pthread_create()` fail during startup.
- Cause: `miner_start()` returned immediately without stopping and joining the
  workers created earlier in the same call.
- Status: fixed; startup failure stops, joins, and frees the partial worker set.

### BUG-022: Invalid local runtime limits reached unsafe setup paths

- Severity: medium
- Area: CLI/runtime configuration
- Reproduction: run `bench` with an out-of-range bit width or configure an
  invalid port/thread count.
- Cause: inputs were passed through `atoi()` and into candidate/job or socket
  setup without range validation.
- Status: fixed; runtime bounds are checked before setup.

### BUG-023: Explorer silently discarded invalid persisted shares

- Severity: high
- Area: explorer startup/recovery
- Reproduction: corrupt one raw share row or remove its parent, then restart
  the explorer.
- Cause: `Load()` ignored parse/consensus errors and unresolved parents, then
  built a ledger from the remaining rows.
- Status: fixed; startup now fails loudly on invalid records or unresolved
  persisted parents.

### BUG-024: Science reorg recovery deduplicated across epochs

- Severity: medium
- Area: science claim recovery
- Reproduction: use the same miner offset in a side branch and an earlier
  main-chain epoch, then reorg while recovering the side claim.
- Cause: recovery checked only `(miner, k)` globally, while consensus dedup is
  scoped to the science epoch.
- Status: fixed; recovery compares the claim's epoch as part of the key.

### BUG-025: Explorer stored uint64 monetary fields as signed BIGINT

- Severity: high at the wire boundary
- Area: explorer persistence and display
- Reproduction: include a signed transaction with an amount or fee above
  `math.MaxInt64`; the node accepts the share and skips it during replay.
- Cause: Postgres columns and Go storage/UI types narrowed wire `uint64`
  values to signed `BIGINT`/`int64`, causing insertion failure or negative
  display values.
- Status: fixed; monetary and nonce columns migrate to `NUMERIC(20,0)` and
  the explorer preserves them as `uint64` values.

### BUG-026: Mempool selection ignored transaction fees

- Severity: medium
- Area: transaction relay and block assembly
- Reproduction: queue a low-fee transaction before a higher-fee transaction
  from another sender, then select one transaction for a block.
- Cause: selection copied the insertion-order prefix, making fee priority an
  accidental property of arrival order.
- Status: fixed; selection chooses the highest fee among nonce-ready sender
  prefixes, with a C regression check.

### BUG-027: P2P peers had no handshake or inbound admission bound

- Severity: medium
- Area: node P2P resource control
- Reproduction: connect peers that never send `MSG_HELLO`, or exceed the
  listener's intended inbound peer budget.
- Cause: an accepted socket became usable immediately and inbound capacity was
  not tracked separately from outbound connections.
- Status: fixed; peers must send a valid hello within ten seconds, inbound
  peers are capped at 16, and listener setup failures close the socket.

### BUG-028: Multi-batch synchronization stopped after 500 shares

- Severity: high
- Area: node chain synchronization
- Reproduction: synchronize from a peer whose unknown tip is more than one
  500-share response beyond the receiver, with both batches arriving within
  the five-second duplicate-request window.
- Cause: duplicate suppression remembered only the remote tip. The terminal
  `HELLO` repeated that tip and no timer retried the suppressed request.
- Status: fixed; suppression also records the local chain-entry count, so any
  accepted main- or side-chain batch immediately enables the next locator.

### BUG-029: A stale persisted peer table disabled seed recovery

- Severity: high
- Area: peer discovery bootstrap
- Reproduction: restart with one dead address in `peers.dat` and no explicit
  `CONSTELLA_PEERS`.
- Cause: default seeds were omitted whenever either address table was nonempty,
  while the address store had no failure-removal path.
- Status: fixed; default seeds are always retained and activate after 30
  seconds without an authenticated outbound peer. Cached peers still get the
  first attempt.

### BUG-030: Established sockets could pin all inbound slots

- Severity: high
- Area: P2P availability
- Reproduction: complete 16 handshakes, send `HELLO`, and keep the sockets
  open; every later inbound connection was rejected before authentication.
- Cause: the inbound cap had no eviction policy.
- Status: fixed; at capacity the node evicts the newest connection from an
  overrepresented source netgroup, otherwise the newest connection overall.
  Old and netgroup-diverse peers are retained.

### BUG-031: A legal future-dated tip stalled the built-in miner

- Severity: high
- Area: share construction / liveness
- Reproduction: accept a valid tip timestamped `MAX_FUTURE` seconds ahead of
  local wall time, then construct the next job.
- Cause: jobs used bare wall time even though a child may be at most 600
  seconds behind its parent.
- Status: fixed; child jobs use `max(parent_time, wall_time)`.

### BUG-032: One orphan proof amplified into many payloads

- Severity: high
- Area: C and Go orphan pools
- Reproduction: mine one valid unknown-parent header, then resend it with many
  different transaction/claim payloads.
- Cause: the share ID commits only the header, while orphan dedup compared the
  entire raw message and did not verify the header's payload root.
- Status: fixed; both implementations validate the root before caching and
  deduplicate by header ID. The C node keeps signature checks behind PoW.

### BUG-033: Consensus-invalid disk records survived recovery

- Severity: high
- Area: sharechain persistence
- Reproduction: place a fully framed but invalid record in `shares.v3`, then
  restart repeatedly.
- Cause: replay advanced the last-good offset before checking whether the
  record was accepted and silently skipped invalid/orphan/duplicate records.
- Status: fixed; only accepted parent-before-child records advance the durable
  prefix. Corrupt suffixes are truncated and synced, healing failures abort
  startup, and read I/O errors fail closed without truncating data.

### BUG-034: Historical side claims could poison current mining jobs

- Severity: high
- Area: science-lane reorg recovery
- Reproduction: retain a local claim on a side branch from an older epoch,
  then rebuild state while mining in a later epoch.
- Cause: recovery validated the claim in its historical region and inserted it
  into the current template; the node then mined shares its own validator
  rejected. Anchor-changing recovery also cleared newly recovered claims after
  adding them.
- Status: fixed; recovery first installs the next share's exact region, clears
  stale claims, and admits only side claims from the active epoch that verify
  against the active anchor.

### BUG-035: Newly generated payout keys were not durable

- Severity: high
- Area: wallet / node key storage
- Reproduction: lose power after first-run key creation but before filesystem
  writeback, after the node has begun mining to the generated address.
- Cause: key creation used one unchecked `write` and no file or directory
  synchronization.
- Status: fixed; creation writes a mode-0600 temporary inode completely,
  syncs it, publishes it without replacement via `link`, and syncs the parent
  directory before returning the key to the caller.

### BUG-036: Seeds bypassed outbound eclipse defenses

- Severity: high
- Area: peer discovery
- Reproduction: configure eight or more seeds, including several from one
  netgroup.
- Cause: seed dials bypassed both the eight-outbound cap and the netgroup
  exclusion used for learned peers, permanently crowding out table selection.
- Status: fixed; configured, DNS, and learned peers now share one outbound
  budget and one netgroup-diversity rule.

### BUG-037: Explorer ledger checks ignored every account after the first 64

- Severity: medium
- Area: consensus monitoring
- Reproduction: build a ledger with more than 64 accounts and wait through
  repeated node cross-checks.
- Cause: every pass sorted the addresses and truncated the same prefix, while
  the UI still reported an unqualified ledger match.
- Status: fixed; bounded checks rotate through the complete address set, and
  ledgers above the bound are explicitly labelled as sampled coverage.

### BUG-038: The explorer container omitted a header required by its drift gate

- Severity: release blocker
- Area: explorer build / protocol compatibility
- Reproduction: build `explorer/Dockerfile` from the repository root.
- Cause: the protocol drift test was extended to compare gossip constants in
  `src/net.h`, but the container build copied only `params.h` and `science.h`.
  Host tests passed because all repository headers were present; the shipped
  image failed its test stage.
- Status: fixed; the explorer build now copies all three guarded C headers,
  and `CONSTELLA_CI=1` keeps a missing header as a hard build failure.

### BUG-039: In-flight science results poison the pool after an epoch change

- Severity: release blocker
- Area: miner-to-node science result delivery
- Observed 2026-09-28 on both ASUS Gate 2 nodes: the chain stopped at height
  1792 at 13:46:58 UTC while mining and `found` counters continued increasing.
- Cause: `refresh_sci_region()` clears the pool and changes the worker's
  region, but a prior-region result can still arrive through the pipe.
  The pipe carries only `(k, g)`, and `drain_sci()` admits results without
  checking their region. An invalid first claim then enters every template;
  it cannot be spent because every resulting share fails validation. A full
  pool also discards new results. `drain_found()` ignores `CH_INVALID`, hiding
  the failure from logs.
- Confirmation: each live node had exactly one old-anchor-valid,
  current-anchor-invalid claim at pool index 0; its other 15 claims were
  valid in the current region. All four templates on each node included the
  bad claim. One captured share per node had valid quadruplet work and a
  matching payload root, but `chain_submit()` returned `CH_INVALID`.
  The exact scheduling of the original stale delivery was not captured.
- Evidence: [public live-state capture](../deploy/testnet-five/evidence/2026-09-28-asus-stall.json).
  Claim validity was checked with the C `--sci` vector interface under both
  anchors; proof and payload root were independently checked in Python.
- Status: **fixed and deployed to all five isolated gate nodes, 2026-09-28**.
  The pipe reader validates claims against the active region before admission;
  unexpected local-share rejections are logged. The regression feeds both
  captured stale claims followed by fresh work through the actual pipe reader,
  failing before the fix and passing afterward. No consensus rule changed.
  Host and Docker suites passed 673/673 C checks, Python cross-checks, thermal
  simulation, snapshot tests, and the size gate. ASUS resumed from 1792 and
  crossed 2048/2049; the local group crossed 7168/7169. See the
  [recovery evidence](../deploy/testnet-five/evidence/2026-09-28-bug039-recovery.json).

### BUG-040: Fork sync repeatedly requested the same canonical batch

- Severity: release blocker
- Area: live fork synchronization / GETCHAIN pagination
- Observed in the 2026-09-28 Gate 2 live heal. The forks diverged after height
  789. ASUS's canonical locator first matched genesis, so the winning peer
  returned heights 1–500, which ASUS already knew. The next request repeated
  the unchanged canonical locator. A frozen ASUS checkpoint at height 3894
  contained no winning-branch records beyond the divergence despite connected
  peers and accumulating orphans. The prior chain-count retry guard cannot
  advance either a duplicate-only batch or a still-weaker received branch.
- Fix: retain each peer's last validated received share, including duplicates,
  prepend it to the next locator, and include cursor movement in retry
  suppression. Keep the canonical locator as fallback and reset peer progress
  on connection-slot reuse. Invalid/orphan messages cannot advance the cursor.
- Regression: real public fork records exercise the actual node message
  handler, duplicate-only progress without chain-count changes, weaker-branch
  progress without tip changes, malformed input, and connection reset.
- Status: fixed and live-verified on all five testnet nodes. Host and image
  suites passed 676/676 top-level checks, including the forked regression.
  After restart with the fix, a subsequent live heal converged all five nodes
  at height 9402 with identical full tip, balances, nonces, and science totals;
  the independent Go explorer matched that exact checkpoint. The losing
  branch's transfer was recovered once at height 9349 without resubmission.
  No node restarted during that heal. Full Gate 2 remains pending its remaining
  acceptance checks; see `deploy/testnet-five/GATE2.md` and the public evidence.

### BUG-041: Zero-duty pause still permits slow mining

- Severity: operational safety / release blocker for advertised pause behavior.
- Area: miner throttling, battery pause, sensor outage and hard thermal stop.
- Observed during Craig's ASUS school trip on 2026-09-29: status reported
  `duty=0% (on battery, paused)` but approximately 100,000 candidates/second
  continued to be scanned. The isolated ASUS branch advanced from 22775 to
  22783. The Gate 3 isolated lab also mined a new valid share with duty set to
  zero; this was valid chain growth, not persistence corruption.
- Cause: `throttle_tick()` sleeps 250–500 ms at zero duty, then returns.
  Both mining callbacks check only shutdown/generation afterward, so they
  admit another search batch despite the controller remaining at zero duty.
- Fix: both mining lanes wait for positive duty, checking shutdown and job
  generation after bounded sleeps. The wait also precedes range reservation.
- Regression: real worker pause/resume, unchanged search cursors, current-job
  resume and prompt shutdown; fails against the original worker code. Host,
  native x86 and ARM image suites pass 732/732 checks. All three sampler pause
  causes passed an isolated integration test; mini passed a live real-sensor
  outage with zero scans and science work while peer sync continued.
- Status: fixed, deployed and verified on all six nodes, 2026-09-30. All six
  canonical paths agree at 45774; a full offline C replay matches the Go
  explorer's balances, nonces and all ledger totals at that exact tip. See
  [verification report](../deploy/testnet-five/BUG041.md).

### BUG-042: Allocation failure during replay can truncate healthy history

- Severity: high, persistence/data loss on memory pressure.
- The old loader treated chain allocation failure as invalid consensus data
  and truncated the unread suffix. Reproduced on a disposable public fixture.
- Fixed locally: distinct `CH_ERROR`, non-destructive resource/I/O failures,
  failing daemon exit, and allocation-fault regression with byte preservation.
- Not deployed. See [production review](production-readiness-2026-09-30.md).

### BUG-043: Concurrent chain writers are not excluded

- Severity: high, shared-volume corruption risk.
- Fixed locally: exclusive advisory lock before replay/repair, retained for
  the writer lifetime. Two-process exclusion and release tests pass.
- All writers must use the new implementation; network-filesystem behavior is
  not validated. Not deployed.

### BUG-044: Miner shutdown hangs under pipe backpressure

- Severity: availability and graceful-shutdown failure.
- Reproduced with both output pipes full: the old worker blocks in `write` and
  `miner_stop` cannot join. Fixed with atomic nonblocking records and bounded
  waits; the stop flag is now lock-free atomic across threads and signals.
- Regression fails on old code and passes after the fix. Not deployed.

### BUG-045: Explorer fork synchronization repeats canonical batches

- Severity: availability / stale explorer state.
- The C-node cursor fix did not cover the Go indexer. The explorer now advances
  its per-connection locator on validated duplicates and weaker-fork shares,
  retaining canonical fallback and clearing the cursor on reconnect.
- Fixture test passes; removing cursor behavior makes it fail. Not deployed.

### BUG-046: Chosen account prefixes create ledger hash collisions

- Severity: high, persistent replay denial-of-service risk.
- Recipient addresses sharing their first four bytes created one long index
  cluster. The 4,096-account regression reproduces the problem.
- Fixed locally with a fresh random keyed full-address hash. Index placement
  is not consensus data; balances and account insertion order are unchanged.
  This does not solve unbounded account growth. Not deployed.

### BUG-047: Public payout override unnecessarily accesses a spending wallet

- Severity: key-exposure hardening.
- `CONSTELLA_ADDR` previously loaded or created `wallet.key` before applying
  the public override. It now bypasses the payout wallet, retaining only the
  separate network identity. A real disposable-node regression verifies this.
- Wallet wiping uses `crypto_wipe`; existing key files are preserved. This
  is not a substitute for offline custody or backup/restore. Not deployed.

## Protocol Decisions / Limitations

### DESIGN-001: State-invalid transactions remain in blocks

The node validates transaction signatures when accepting a share. During ledger
replay, zero-amount, wrong-nonce, and underfunded transactions are skipped
deterministically rather than invalidating the share. This is documented in
`docs/protocol.md`. It is safe only if that behavior is intentional; changing
it now would be a consensus fork.

### DESIGN-002: Explorer trusts transaction signatures

The Go explorer independently checks work, linkage, commitments, retargeting,
timestamps, and science claims, but does not currently implement Monocypher's
BLAKE2b-based EdDSA verifier. It therefore trusts the node for signatures.

### DESIGN-003: Ledger replay is O(n) on every tip change

The explorer still rebuilds its derived ledger from the best chain, and so
does the node: `ledger_build()` always replays genesis..tip. An earlier
tip-bound snapshot subsystem was removed (no round-trip, corrupt-file, reorg,
or OOM-during-restore coverage, and it was consensus-adjacent); this remains
a real cost ceiling at height, not yet addressed.

### DESIGN-004: P2P authentication is PSK-configured — **SUPERSEDED 2026-09-27**

HELLO timeouts, a 16-peer inbound cap, partial-frame timeouts, and bounded
queues reduce resource abuse. Operators can set a shared 32-byte
`CONSTELLA_P2P_KEY` and matching `EXPLORER_P2P_KEY` to enable authenticated,
encrypted transport. The unauthenticated default remains trusted-testnet-only;
per-peer identities and key rotation are separate operational design work.

**Superseded by the peer-discovery work.** Both env vars are gone and there is
no unauthenticated mode left. Every connection now runs a two-phase handshake:
each side sends an ephemeral X25519 key and its static identity, then a
signature over `"CSTL-HS1" || eph_self || eph_peer`. Session keys come from the
ephemeral-ephemeral DH, so compromising a node key does not decrypt recorded
sessions. The plaintext path was deleted rather than left switchable — it had
lost its last caller and shipped untested, which is how an unauthenticated path
gets reached by accident.

### DESIGN-005: Consensus calls Fermat probable primes "prime"

The node's consensus test is Fermat base-2 (`PRP2`), not a proof of
primality. A Fermat pseudoprime can therefore satisfy PoW by protocol design;
the Go explorer mirrors that exact rule and separately records a stronger
Baillie-PSW/Miller-Rabin certification for display. Replacing `PRP2` in
consensus would be a network fork, not a local validation fix.

### DECISION-006: Shared PSK is testnet-only — **RESOLVED 2026-09-27**

The optional PSK transport is accepted for trusted testnet operation. Mainnet
deployment is blocked until peers have distinct identities and a documented
key-rotation procedure; a shared secret is not treated as per-peer admission.

**Half resolved.** Peers now have distinct identities (`node.key`, separate
from the payout key, ID = `BLAKE2b-256(pubkey)`), so the shared secret is gone
and that half of the gate is closed. **Key rotation remains unimplemented** and
is still a mainnet gate — losing a node key today means generating a new one
and losing the `tried`-table standing that two-handshake promotion earned.

### DECISION-007: Thermal operating point

The controller remains at an 82 C target, an 88 C automatic cap, and a 95 C
hard stop. The measured controller behavior is stable at the target, and the
hard stop remains fail-safe for sustained overheating or sensor failure.


---

[📡 free trading signals — daily picks](https://194-242-56-10.sslip.io/m/gh)
