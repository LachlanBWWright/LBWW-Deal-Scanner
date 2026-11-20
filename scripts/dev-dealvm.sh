#!/usr/bin/env bash
# Local Vue, live VM API. The API credential stays in Vite's server process.
set -euo pipefail
readonly SCRIPT_DIR="$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
source "$SCRIPT_DIR/_common.sh"
for tool in ssh pnpm; do require_command "$tool"; done
host="${DEALSCANNER_SSH_HOST:-dealvm}"
api_port="${DEALSCANNER_TUNNEL_PORT:-3300}"
frontend_port="${FRONTEND_PORT:-5173}"
[[ "$host" =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]*$ ]] || { echo 'Invalid SSH alias.' >&2; exit 2; }
for port in "$api_port" "$frontend_port"; do
  [[ "$port" =~ ^[0-9]{1,5}$ ]] && ((10#$port > 0 && 10#$port < 65536)) || { echo 'Invalid port.' >&2; exit 2; }
done
control_dir="$(mktemp -d)"
ssh_pid=''
frontend_pid=''
cleanup() {
  trap - EXIT INT TERM
  if [[ -n "$frontend_pid" ]]; then kill "$frontend_pid" 2>/dev/null || true; fi
  if [[ -n "$ssh_pid" ]]; then kill "$ssh_pid" 2>/dev/null || true; fi
  wait 2>/dev/null || true
  rmdir "$control_dir" 2>/dev/null || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
ssh_options=(-o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=10 -o ServerAliveInterval=15 -o ServerAliveCountMax=3 -S "$control_dir/ssh")
ssh "${ssh_options[@]}" -M -N -o ExitOnForwardFailure=yes -L "127.0.0.1:$api_port:127.0.0.1:3000" "$host" &
ssh_pid=$!
ready=false
for attempt in {1..150}; do
  kill -0 "$ssh_pid" 2>/dev/null || { echo 'SSH tunnel failed.' >&2; exit 1; }
  if ssh "${ssh_options[@]}" -O check "$host" >/dev/null 2>&1; then ready=true; break; fi
  sleep 0.2
done
[[ "$ready" == true ]] || { echo 'SSH tunnel did not become ready.' >&2; exit 1; }
remote_secret="$(ssh "${ssh_options[@]}" "$host" python3 - <<'PY'
from pathlib import Path
import re
import shlex
import sys
text = Path('/home/ubuntu/dealscanner/.env').read_text()
match = re.search(r'^\s*(?:export\s+)?API_SECRET\s*=([^\n]*)$', text, re.MULTILINE)
parts = shlex.split(match[1], comments=True) if match else []
if not parts or not parts[0]:
    sys.exit('VM API authentication is missing. Run scripts/configure-dealvm-api.sh once.')
sys.stdout.write(parts[0])
PY
)"
echo "Vue: http://127.0.0.1:$frontend_port — live API on $host through SSH."
echo 'Changes made in this dashboard affect the live VM.'
DEALSCANNER_API_SECRET="$remote_secret" VITE_VM_DEV=true VITE_API_TARGET="http://127.0.0.1:$api_port" \
  pnpm --dir "$REPO_ROOT/frontend" run dev --host 127.0.0.1 --port "$frontend_port" --strictPort &
frontend_pid=$!
unset remote_secret
wait -n "$ssh_pid" "$frontend_pid"
