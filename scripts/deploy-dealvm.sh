#!/usr/bin/env bash
set -euo pipefail

readonly SCRIPT_DIR="$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
source "$SCRIPT_DIR/_common.sh"

usage() {
  cat <<'HELP'
Usage: scripts/deploy-dealvm.sh [host] [--check] [--compact-storage]

Build the current checkout locally and redeploy over SSH (default host: dealvm).
Requires an existing native/systemd installation at /home/ubuntu/dealscanner.
Preserves the remote .env and systemd unit. Never uploads a local database.
--check performs read-only local/remote prerequisite checks without building.
The checkout, including uncommitted changes, is the deployment source.
HELP
}

host=dealvm
check_only=false
compact_storage=false
host_set=false
for argument in "$@"; do
  case "$argument" in
    -h|--help) usage; exit 0 ;;
    --check) check_only=true ;;
    --compact-storage) compact_storage=true ;;
    -*) echo "Unknown option: $argument" >&2; exit 2 ;;
    *)
      if [[ "$host_set" == true || ! "$argument" =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]*$ ]]; then
        echo 'Provide one SSH host alias.' >&2
        exit 2
      fi
      host="$argument"
      host_set=true
      ;;
  esac
done

for tool in docker ssh rsync sha256sum; do require_command "$tool"; done
readonly remote_dir=/home/ubuntu/dealscanner
readonly image_name=dealscanner:dealvm-native-build
readonly ssh_options=(-o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=10)

if ! docker buildx version >/dev/null 2>&1; then
  echo 'Docker Buildx is required; install the Docker Buildx CLI plugin before deploying.' >&2
  exit 1
fi

run_step 'Checking local Docker engine' docker info --format '{{.OSType}}/{{.Architecture}}'
run_step "Checking existing installation on $host" ssh "${ssh_options[@]}" "$host" 'bash -se' <<'REMOTE'
set -euo pipefail
[[ "$(uname -sm)" == 'Linux x86_64' ]]
for tool in rsync sha256sum python3 flock curl node; do command -v "$tool" >/dev/null; done
test -x /usr/bin/chromium
test -r /home/ubuntu/dealscanner/.env
test -L /home/ubuntu/dealscanner/current
test -x /home/ubuntu/dealscanner/current/dealscanner
systemctl cat dealscanner >/dev/null
sudo -n -l /usr/bin/systemctl stop dealscanner >/dev/null
sudo -n -l /usr/bin/systemctl start dealscanner >/dev/null
printf 'Remote prerequisites passed; existing environment will be preserved.\n'
REMOTE
if [[ "$check_only" == true ]]; then exit 0; fi

artifact_dir="$(mktemp -d "${TMPDIR:-/tmp}/dealscanner-dealvm.XXXXXX")"
container_id=''
cleanup() {
  if [[ -n "$container_id" ]]; then docker rm -f "$container_id" >/dev/null 2>&1 || true; fi
  rm -rf "$artifact_dir"
}
trap cleanup EXIT

run_step 'Building Linux/amd64 release' docker build --progress=plain --platform linux/amd64 --tag "$image_name" "$REPO_ROOT"
container_id="$(docker create "$image_name")"
docker cp "$container_id:/app/dealscanner" "$artifact_dir/dealscanner"
docker cp "$container_id:/app/migrate-db" "$artifact_dir/migrate-db"
docker cp "$container_id:/app/frontend/dist" "$artifact_dir/frontend"
docker cp "$container_id:/root/.cache/ms-playwright-go/1.57.0" "$artifact_dir/playwright-driver"
chmod 755 "$artifact_dir/dealscanner" "$artifact_dir/migrate-db"
cp "$SCRIPT_DIR/activate-dealvm-release.sh" "$artifact_dir/activate-release.sh"
mkdir -p "$artifact_dir/storage/sql"
cp "$SCRIPT_DIR/compact-sqlite-catalog.py" "$SCRIPT_DIR/sqlite-compact-state.sql" "$SCRIPT_DIR/sqlite-compact-evidence.sql" "$artifact_dir/storage/"
cp "$REPO_ROOT/goserver/internal/models/sql/"*.sql "$artifact_dir/storage/sql/"
(
  cd "$artifact_dir"
  find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS
)
readonly release_id="$(date -u +%Y%m%dT%H%M%SZ)-$(basename "$artifact_dir")"
readonly release_dir="$remote_dir/releases/$release_id"
run_step "Uploading release $release_id" rsync -az \
  -e 'ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=10' \
  "$artifact_dir/" "$host:$release_dir/"
run_step 'Verifying and activating release' ssh "${ssh_options[@]}" "$host" \
  "bash '$release_dir/activate-release.sh' '$remote_dir' '$release_id' '$compact_storage'"
printf '\nDeployed %s to %s.\n' "$release_id" "$host"
