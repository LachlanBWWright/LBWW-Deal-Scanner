#!/usr/bin/env bash
# One-time API credential setup. Never prints the credential.
set -euo pipefail
ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=10 dealvm 'bash -se' <<'REMOTE'
set -euo pipefail
result="$(python3 - <<'PY'
import os
from pathlib import Path
import re
import secrets
import tempfile
path = Path('/home/ubuntu/dealscanner/.env')
text = path.read_text()
pattern = re.compile(r'^\s*(?:export\s+)?API_SECRET\s*=([^\n]*)$', re.MULTILINE)
match = pattern.search(text)
if match and match[1].strip().strip('\"\x27'):
    print('existing')
else:
    line = 'API_SECRET=' + secrets.token_urlsafe(48)
    updated = pattern.sub(lambda _: line, text) if match else text.rstrip('\n') + '\n' + line + '\n'
    descriptor, temporary = tempfile.mkstemp(prefix='.api-env-', dir=path.parent)
    with os.fdopen(descriptor, 'w') as output:
        output.write(updated)
    os.replace(temporary, path)
    print('configured')
PY
)"
if [[ "$result" == configured ]]; then
  sudo -n systemctl stop dealscanner
  trap 'sudo -n systemctl start dealscanner' EXIT
  sudo -n systemctl start dealscanner
  trap - EXIT
  echo 'Configured API authentication and restarted the existing service.'
else
  echo 'Existing API authentication preserved; no restart needed.'
fi
REMOTE
