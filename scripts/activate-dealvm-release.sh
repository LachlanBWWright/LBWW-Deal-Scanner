#!/usr/bin/env bash
# Internal remote helper, uploaded with each release by deploy-dealvm.sh.
set -euo pipefail
umask 077

root="${1:?Application directory required}"
release_id="${2:?Release ID required}"
compact_storage="${3:-false}"
[[ "$compact_storage" == true || "$compact_storage" == false ]] || exit 2
[[ "$release_id" =~ ^[a-zA-Z0-9._-]+$ ]] || exit 2
release="$root/releases/$release_id"
exec 9>"$root/.deploy.lock"
flock -n 9 || { echo 'Another deployment is activating.' >&2; exit 1; }
cd "$release"
sha256sum --check --quiet SHA256SUMS
test -x dealscanner
test -f frontend/index.html
test -f playwright-driver/package/cli.js
test -x playwright-driver/node
test -r "$root/.env"
previous="$(readlink -f "$root/current")"
test -x "$previous/dealscanner"
# Reject insufficient backup space before stopping a healthy service.
if [[ -f "$root/data/dealscanner.db" ]]; then
  python3 - "$root/data/dealscanner.db" <<'SPACE'
import os
import sys

path = sys.argv[1]
filesystem = os.statvfs(os.path.dirname(path))
available = filesystem.f_bavail * filesystem.f_frsize
required = os.stat(path).st_size + 128 * 1024 * 1024
if available < required:
    print('Not enough free space for a SQLite backup; service was not stopped.', file=sys.stderr)
    sys.exit(1)
SPACE
fi
backup=''
compact_backup="$root/data/dealscanner.db.before-cleanup-$release_id"
if [[ "$compact_storage" == true ]]; then
  test -f storage/compact-sqlite-catalog.py
  test ! -e "$compact_backup"
fi
service_touched=false

switch_release() {
  ln -s "$1" "$root/.current-$release_id"
  mv -Tf "$root/.current-$release_id" "$root/current"
}

recover() {
  local status=$?
  trap - EXIT
  rm -f "$root/.current-$release_id"
  if [[ "$status" -ne 0 && "$service_touched" == true ]]; then
    echo 'Activation failed; restoring the previous application release.' >&2
    if sudo -n systemctl stop dealscanner; then
      if [[ "$compact_storage" == true && -f "$compact_backup" ]]; then
        mv "$root/data/dealscanner.db" "$root/data/dealscanner.db.failed-$release_id"
        for suffix in -wal -shm; do
          if [[ -f "$root/data/dealscanner.db$suffix" ]]; then
            mv "$root/data/dealscanner.db$suffix" "$root/data/dealscanner.db.failed-$release_id$suffix"
          fi
        done
        mv "$compact_backup" "$root/data/dealscanner.db"
      fi
      switch_release "$previous"
      sudo -n systemctl start dealscanner || echo 'Previous service could not be started; manual recovery required.' >&2
    else
      echo 'Could not stop the service; manual recovery required.' >&2
    fi
    if [[ "$compact_storage" == true ]]; then
      echo 'Compact-storage activation failed; database and executable rollback attempted together.' >&2
    else
      echo "Database backup: ${backup:-not created}. Database is not automatically reverted; startup may have migrated it." >&2
    fi
  fi
  exit "$status"
}
trap recover EXIT
service_touched=true
sudo -n systemctl stop dealscanner

# Startup performs migrations even without an explicit migrate-db invocation.
# Stop all application writes before taking an online SQLite backup.
if [[ "$compact_storage" == true ]]; then
  python3 storage/compact-sqlite-catalog.py --database "$root/data/dealscanner.db" \
    --cleanup-trigger storage/sql/listing_catalog_cleanup.sql --offline --rollback-path "$compact_backup"
  backup="$compact_backup"
elif [[ -f "$root/data/dealscanner.db" ]]; then
  backup="$root/data/dealscanner.db.backup-$release_id"
  python3 - "$root/data/dealscanner.db" "$backup" <<'PY'
import os
import sqlite3
import sys

source = sqlite3.connect(sys.argv[1], timeout=60)
destination = sqlite3.connect(sys.argv[2])
with destination:
    source.backup(destination)
destination.close()
source.close()
os.chmod(sys.argv[2], 0o600)
PY
  printf 'Database backup: %s\n' "$backup"
fi
switch_release "$release"
sudo -n systemctl start dealscanner
for attempt in $(seq 1 300); do
  if systemctl is-active --quiet dealscanner && curl --fail --silent --max-time 3 http://127.0.0.1:3000/ >/dev/null; then
    python3 - "$root" "$release" "$previous" "$backup" <<'PRUNE'
import os
import shutil
import sys
from pathlib import Path

root = Path(sys.argv[1])
keep_releases = {Path(p).resolve() for p in sys.argv[2:4] if p}
keep_backups = {Path(sys.argv[4]).resolve()} if sys.argv[4] else set()

releases_dir = root / "releases"
if releases_dir.is_dir():
    entries = sorted(
        (p for p in releases_dir.iterdir() if p.is_dir()),
        key=lambda p: p.stat().st_mtime,
        reverse=True,
    )
    for old in entries[3:]:
        if old.resolve() not in keep_releases:
            shutil.rmtree(old, ignore_errors=True)

data_dir = root / "data"
if data_dir.is_dir():
    backups = sorted(
        data_dir.glob("dealscanner.db.backup-*"),
        key=lambda p: p.stat().st_mtime,
        reverse=True,
    )
    for old in backups[3:]:
        if old.resolve() not in keep_backups:
            try:
                old.unlink()
            except OSError:
                pass
PRUNE
    printf 'Release %s is responding. Previous release: %s\n' "$release_id" "$previous"
    exit 0
  fi
  sleep 2
done
echo 'Release failed its HTTP readiness check.' >&2
exit 1
