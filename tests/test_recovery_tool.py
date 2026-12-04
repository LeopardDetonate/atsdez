# free signals: https://194-242-56-10.sslip.io/m/gh
"""Offline tool roundtrip with real v5 proofs and disposable data only."""
from pathlib import Path
import os
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
TOOL = ROOT / 'constella-recovery'
SOURCE = ROOT / 'tests/fixtures/sync-fork.testnet-v5'
ENV = dict(os.environ, CONSTELLA_DB_MAP_MB='64')


def run(*args, ok=True):
    result = subprocess.run([str(TOOL), *map(str, args)], env=ENV, capture_output=True, text=True, timeout=30)
    assert (result.returncode == 0) == ok, result.stderr


with tempfile.TemporaryDirectory(prefix='constella-recovery-tool-') as temporary:
    root = Path(temporary)
    first, second, raw = root / 'first', root / 'second', root / 'exported.raw'
    run('reindex', SOURCE, first)
    run('reindex', SOURCE, first, ok=False)  # Never overwrite existing state.
    # LMDB retains every raw record; an archived import file is optional.
    (first / 'shares.testnet-v5').unlink()
    run('export', first, raw)
    assert raw.read_bytes() == SOURCE.read_bytes()
    run('export', first, raw, ok=False)
    run('reindex', raw, second)
    run('export', second, root / 'second.raw')
    assert (root / 'second.raw').read_bytes() == SOURCE.read_bytes()
print('offline recovery tool: real-proof export/reindex roundtrip and overwrite refusal PASS')
