# Observatory on recovery testnet

Craig runs these steps on the dedicated AMD64 Lightsail host. This packet targets the November 2 recovery stack at `/opt/constella-recovery-1`, chain `743c9132822e62ea`. Use a maintenance window. Do not run the original launcher's init or start commands on an existing stack. No new network, mainnet activation, miner changes, public ports, database rebuild or key migration.

## Before the window

Keep the original packet, private runtime.env, node volume, database volume and images intact. Check your current off-host recovery backup and restore test. Make a new backup if needed. Plan room for the dump, WAL, images and index **in addition to 20 GiB free**. Check both Docker and database storage if separated. Check that the storage timer and alerts work. Use Docker Engine with the containerd image store, Docker Compose with multiple env-file support, Bash and Python 3.11+. The two application images are static Linux AMD64. A different image store may remap image IDs. Stop on any lock mismatch.

Copy the archive and checksum to the host via your usual secure channel. Compare the archive hash against the local release before unpacking. Use the local Docker daemon with sufficient permissions. Run these commands from the directory containing both files.

```bash
set -euo pipefail
umask 077
sha256sum -c observatory-20261222.tar.gz.sha256
mkdir -m 700 /opt/constella-observatory-20261222
tar -xzf observatory-20261222.tar.gz -C /opt/constella-observatory-20261222
cd /opt/constella-observatory-20261222
sha256sum -c SHA256SUMS
export DOCKER_HOST=unix:///var/run/docker.sock
unset DOCKER_CONTEXT
df -h /var/lib/docker /opt /var/backups
systemctl list-timers --all | grep -i constella
docker load -i images.tar
python3 -B rollout.py preflight
```

Preflight checks the frozen base Compose file, original image IDs, both candidates, running services, mounts, resource caps, port bindings, private Postgres, mining off, disk and ledger. Expect a positive height, 64-digit hex tip, fresh check=ok and matching nonzero account counts. Stop on any difference. A stale public endpoint or mismatched host profile needs investigation before replacement. Check local HTTP and public HTTPS independently.

Save fresh configuration and a consistent SQL dump in private storage. Use a new directory. The dump contains the Explorer database, not the validator backup.

```bash
backup=/var/backups/constella-observatory-20261222
mkdir -m 700 "$backup"
cp -p /opt/constella-recovery-1/deploy/testnet-recovery-1/{runtime.env,compose.yml} "$backup/"
cp /opt/constella-recovery-1/release.json "$backup/"
docker exec constella-recovery-1-postgres-1 pg_dump -U constella -d explorer_recovery_1 -Fc > "$backup/explorer.dump"
docker exec -i constella-recovery-1-postgres-1 pg_restore -l < "$backup/explorer.dump" > "$backup/contents"
test -s "$backup/contents"
(cd "$backup" && sha256sum runtime.env compose.yml release.json explorer.dump > SHA256SUMS)
python3 -B check.py 0 --public
```

Copy the backup privately off host. Verify `sha256sum -c SHA256SUMS` there. The listing is only an archive readability check. Rehearse restore on an isolated machine with the same Postgres image already loaded, from the copied directory.

```bash
set -euo pipefail
pg=$(python3 -c 'import json; print(json.load(open("release.json"))["images"]["postgres"])')
db=$(docker run --rm -d --network none --pull never --memory 384m --cpus 0.25 -e POSTGRES_USER=constella -e POSTGRES_DB=restored -e POSTGRES_PASSWORD=isolated "$pg")
trap 'docker stop "$db"' EXIT
for i in {1..90}; do docker exec "$db" pg_isready -h 127.0.0.1 -U constella -d restored && break; sleep 2; done
docker exec -i "$db" pg_restore --exit-on-error -U constella -d restored < explorer.dump
docker exec "$db" psql -XAt -U constella -d restored -c "SELECT key,value FROM meta WHERE key IN ('chain_id','height','tip','check') ORDER BY key"
docker stop "$db"
trap - EXIT
```

Require the recovery chain, expected backup checkpoint and ledger status. Keep the previous verified backup. Do not restore over the live database during a software rollback.

## Phase 1 — Discoveries

From the extracted directory, record baseline health, storage and service usage. The existing time index may already be present. The index command verifies the chain, uses autocommit and builds it concurrently only if missing. It refuses an invalid or unexpected definition. A timeout can leave an invalid index. Stop for database review in that case.

```bash
cd /opt/constella-observatory-20261222
docker stats --no-stream constella-recovery-1-{node,explorer,postgres}-1
python3 -B rollout.py index
python3 -B rollout.py discoveries
```

This recreates only Explorer. PostgreSQL and node container IDs must stay unchanged. Expect temporary HTTP 503 during recovery. After recovery and a fresh ledger check, run the following checks. Re-run a sample if the tip advances between reads. Never proceed with repeated mismatches.

```bash
python3 -B rollout.py status
python3 -B check.py 1
python3 -B check.py 1 --public
h=$(python3 -B check.py 1 | python3 -c 'import json,sys; print(json.load(sys.stdin)["height"])')
sleep 60
python3 -B check.py 1 --public --after "$h"
```

Open https://explorer.catasterism.xyz/observatory and watch live Discoveries. Expect up to 128 contiguous canonical proofs, no peer telemetry, stream updates through Apache, accurate reconnect after 90 seconds and current full-account checks. At most 32 streams can be open at once. Check the proxy if local streaming succeeds and HTTPS stalls. Verify the broader Explorer still responds normally. No Apache edits are bundled.

Observe under representative traffic before phase 2. Check latency, storage, memory, CPU and logs against baseline. Keep the 512/1536/384 MiB and 0.50/0.50/0.25 CPU limits for node/Explorer/Postgres. Hold for investigation on sustained latency or validation regression, unexpected observation loss, stale data, restarts, OOM or disk pressure. Roll back on ledger mismatch, service degradation or persistent readiness failure. Local fixture results cannot establish sustained Lightsail capacity.

```bash
docker stats --no-stream constella-recovery-1-{node,explorer,postgres}-1
for service in node explorer postgres; do
  docker inspect -f '{{.Name}} {{.Image}} running={{.State.Running}} oom={{.State.OOMKilled}} restarts={{.RestartCount}}' "constella-recovery-1-$service-1"
  docker logs --since 10m --tail 60 "constella-recovery-1-$service-1"
done
df -h /var/lib/docker
```

## Phase 2 — Peer network

Only after phase 1 passes and you have verified a recent stopped-node backup off host. Keep identity material private. If a new backup is needed, schedule a separate validator interruption, check available disk first and use a new destination. Run the following block in a subshell so the restart trap also runs on failure.

```bash
(
  set -euo pipefail
  umask 077
  set -C
  reader=$(python3 -c 'import json; print(json.load(open("/opt/constella-recovery-1/release.json"))["images"]["backup_reader"])')
  test "$reader" = sha256:2e0b81d60597f449baa56dc25d355367869d2dca4cd57e866f1e2b52af3eb55f
  docker image inspect "$reader" >/dev/null
  cd /var/backups/constella-observatory-20261222
  node=constella-recovery-1-node-1
  docker stop -t 60 "$node"
  trap 'docker start "$node"' EXIT
  test "$(docker inspect -f '{{.State.ExitCode}}' "$node")" = 0
  docker run --rm --network none --pull never --read-only --mount type=volume,src=constella-recovery-1-node-data,dst=/data,readonly,volume-nocopy "$reader" tar -C /data -cf - . > node.tar
  docker start "$node"
  trap - EXIT
  tar -tf node.tar >/dev/null
  sha256sum node.tar > node.tar.sha256
)
```

Copy privately and verify `sha256sum -c node.tar.sha256` off host. Rehearse on the isolated restore machine with the original image loaded. Use a new private directory on encrypted storage. Never run two networked copies of the same identity.

```bash
set -euo pipefail
umask 077
sha256sum -c node.tar.sha256
restore=$(mktemp -d "$PWD/restore.XXXXXXXX")
tar -xf node.tar -C "$restore"
image=sha256:0f6902d4af5375e01b68edaaf4108c242e3d7116767659a4aac1845c6caff0a0
copy=$(docker run -d --pull never --network none --cap-drop ALL --read-only --tmpfs /tmp:size=16m \
  --memory 512m --cpus 0.5 -e CONSTELLA_DATA=/data -e CONSTELLA_MINE=0 \
  -e CONSTELLA_PEERS=127.0.0.1:1 -v "$restore:/data" "$image")
trap 'docker stop -t 60 "$copy"' EXIT
sleep 60
docker logs --tail 30 "$copy"
docker stop -t 60 "$copy"
trap - EXIT
docker inspect -f '{{.State.ExitCode}} {{.State.OOMKilled}}' "$copy"
```

Expect validation-only mode, the saved height and ledger, then `0 false`. Keep the private restore data protected. A stopped network copy can be ahead of the previous Explorer dump. Do not mix these files into a live deployment.

Phase 2 publishes observed transport IDs, peer links, passive RTT and proof events including connections from short-lived wallet clients. Ensure this disclosure is intended before enabling it. IPs and private keys are excluded. This view covers a single observer. A socket write does not establish remote acceptance.

```bash
cd /opt/constella-observatory-20261222
python3 -B check.py 1 --public
python3 -B rollout.py peers
```

Both applications restart. The database remains in place. Wait for validation, a fresh account check and telemetry samples.

```bash
python3 -B rollout.py status
python3 -B check.py 2
python3 -B check.py 2 --public
h=$(python3 -B check.py 2 | python3 -c 'import json,sys; print(json.load(sys.stdin)["height"])')
sleep 60
python3 -B check.py 2 --public --after "$h"
```

Expect one active validation-only observer matching the Explorer height and full tip, at least one authenticated link and both views available. Review any loss, truncation or increasing rejected count. The node can initially report loss while the receiver starts. The shared socket uses a private 1 MiB tmpfs with read-only node mount. Both apps retain their existing container UID and dropped capabilities. A hard receiver crash can leave a stale socket while the node holds the mount. Never unlink a live socket. Roll back to phase 1, verify it, then reapply phase 2 after both mounts have closed. Repeat resource and health checks.

## Rollback

Use the current phase's command only. Run from the extracted directory. These commands replace only the indicated applications using original image IDs. No automatic rollback, volume deletion, database restore, reindex, index drop, miner change or key change occurs. The optional index remains compatible with the previous Explorer.

From phase 2, restore the original validator and Discoveries Explorer. Wait for recovery before checking.

```bash
python3 -B rollout.py undo-peers
python3 -B check.py 1
python3 -B check.py 1 --public
```

From phase 1, restore the original Explorer only. Wait for recovery before checking.

```bash
python3 -B rollout.py undo-discoveries
python3 -B check.py 0
python3 -B check.py 0 --public
```

Expect healthy advancing recovery testnet and no Observatory link after full rollback. If the database or node reports incompatible state, stop and preserve all data for recovery review. Do not force a downgrade. Keep the overlay files for future operations. Docker restarts retain container settings, but using the original Compose file alone for a future recreate would omit the overlays.
