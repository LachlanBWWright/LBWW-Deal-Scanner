# Repository command scripts

These scripts provide stable entry points for developers, CI, and code agents. Run
them from any working directory; each script resolves the repository root itself.

| Command | Suggested command name | Purpose |
| --- | --- | --- |
| `./scripts/dev.sh` | `dev` | Start the active Go API and Vue dev server together. |
| `./scripts/lint.sh` | `lint` | Run frontend typechecking/ESLint plus Go format, vet, and NilAway checks. |
| `./scripts/test.sh` | `test` | Run the active Go test suite. |
| `./scripts/build.sh` | `build` | Build the production Vue assets and Go binary. |
| `./scripts/prod-smoke.sh` | `prod-smoke` | Build and boot the production Docker image, then verify HTTP and SQLite startup. |
| `./scripts/verify.sh` | `verify` | Run lint, tests, and native production builds. |
| `./scripts/ci.sh` | `ci` | Install locked dependencies and reproduce CI verification plus the container smoke test. |

`prod-smoke` and `ci` require a running Docker daemon. Override the smoke-test
port with `SMOKE_PORT` and its local image tag with `IMAGE_NAME` when needed.

## SSH redeployment to dealvm

The existing production VM runs native Linux/amd64 binaries under the
`dealscanner` systemd service. Use this path for SSH redeployments:

```bash
# Read-only prerequisite checks; no build, upload, or restart.
./scripts/deploy-dealvm.sh --check

# Build the current checkout and activate a new release.
./scripts/deploy-dealvm.sh

# Optionally use another SSH alias for the same VM layout.
./scripts/deploy-dealvm.sh my-dealvm-alias
```

Run from any directory. Requires local Docker with a running engine and the Buildx plugin, Bash,
OpenSSH, rsync, and GNU find/sort/xargs/sha256sum. The SSH alias must already have
an installed identity and trusted host key. SSH uses batch authentication and
strict host checking; unlock any protected identity through your SSH agent first.

The remote prerequisites are the existing `/home/ubuntu/dealscanner` installation,
a readable `.env`, `current` pointing to an executable release, the installed
systemd unit, Chromium at `/usr/bin/chromium`, Node, Python 3, rsync, curl,
sha256sum, flock, and noninteractive sudo permission to stop/start `dealscanner`.
The script does not bootstrap the VM or install packages.

Deployment builds the current working tree (including uncommitted changes) with
the root Dockerfile for Linux/amd64. It extracts the server, migration binary,
Vue assets, and pinned Playwright driver into a unique remote release. It
preserves the remote `.env`, database, and systemd unit; no local `.env` is needed.
The standalone `value-items` and `value-tradeups` CLI tools are not packaged by
this script or the current Dockerfile.

Before activation, the helper checks available space for a full SQLite backup
plus a small reserve; insufficient space aborts before stopping the service.
Archive or compress older backups deliberately when space is low.
All uploaded files are checked against SHA-256 hashes and an
exclusive remote lock prevents simultaneous activations. The helper stops the
service, creates a mode-600 SQLite backup beside the production database, switches
`current` atomically, starts the service, and waits for systemd plus HTTP `/` on
port 3000, allowing up to ten minutes for startup migrations. Downtime includes the database backup and application startup. An HTTP
success checks web readiness, not scanner results or Discord connectivity.

The server runs database migrations at startup, so every deployment backs up the
existing database even without calling `migrate-db`. On activation failure the
helper attempts to restart the previous application release and reports the
backup path. **It does not revert database changes.** An incompatible schema may
require manual recovery from that backup while the service is stopped. Failure
and recovery still return a nonzero deployment exit status. Network loss can
leave the result uncertain; inspect `current` and service status before retrying.
Old releases and backups are retained for recovery and need periodic cleanup.

To inspect the result without changing the service:

```bash
ssh dealvm 'readlink /home/ubuntu/dealscanner/current; systemctl is-active dealscanner; curl --fail --silent --output /dev/null --write-out "%{http_code}\n" http://127.0.0.1:3000/'
```

Run activation tests locally without SSH, Docker, or service changes:

```bash
python3 scripts/test-dealvm-deploy.py
```

`activate-dealvm-release.sh` is the internal remote helper uploaded by the deploy
script. This SSH path is separate from the Oracle/GHCR Docker workflow described
in the root README. `RUN_DB_MIGRATION` is no longer used by the SSH deploy script;
`scripts/migrate-dealvm.sh` remains a separate explicit migration command.

### Develop the Vue dashboard against the live VM

Select **Vue → live VM** in T3, or run `./scripts/dev-dealvm.sh`.
It runs only the frontend on your computer at http://127.0.0.1:5173. Its API
requests go through an SSH tunnel to `dealvm:3000`; no local backend or database
is started. Dashboard edits affect production data. Stop the command to close
both Vite and the tunnel.

Requires the trusted `dealvm` SSH alias, working key/agent, pnpm, and
`pnpm --dir frontend install --frozen-lockfile`. If the VM API secret is unset,
run `./scripts/configure-dealvm-api.sh` once: it generates a credential on the VM,
preserves an existing credential, and restarts only when configuration changes.
The dev command reads it through SSH into Vite's server process. It is never
printed, written locally, or embedded in the browser bundle. Do not run with
shell tracing (`bash -x`). Managed VM mode ignores saved browser host/secret
settings so stale localhost settings cannot redirect requests.

Optional variables: `DEALSCANNER_SSH_HOST` (default `dealvm`),
`DEALSCANNER_TUNNEL_PORT` (3300), `FRONTEND_PORT` (5173).
The frontend and tunnel bind to loopback. No public API port, CORS change, or
application redeployment is needed. `scripts/dev.sh` still runs the local Go
backend and frontend for isolated development.

## Compacting orphaned catalogue data

`scripts/compact-sqlite-catalog.py` is an explicit **offline** maintenance tool.
Stop the scanner and all other writers first; coordinate with `.deploy.lock`.
It is a one-time legacy migration and refuses an already-converted database.
It builds a separate SQLite file, copies all source tables and saved queries,
filters orphaned catalogue derivatives, collapses detail tasks to one per listing
(up to 2,000), moves completion bits to metadata, aggregates never-matched rejection
states into daily counters and 32 sample slots per query, removes redundant indexes,
rebuilds FTS, verifies integrity/references/preserved row counts, then retains the original as
`dealscanner.db.before-cleanup-TIMESTAMP` and switches to the compact copy. It does
not deploy a binary or change environment settings. Match/notification receipts are
preserved, while detail completion receipts move into metadata. The new application
and converted database must be activated together; startup rejects old queue data.

For a native VM deployment, run `./scripts/deploy-dealvm.sh --compact-storage`.
It builds and uploads while the service runs, then stops writers, converts storage,
and activates the new executable. Failed readiness restores both the original
database and previous executable. The migration retains its original file as the
rollback copy instead of making another full backup. Use this flag only for the
one-time legacy conversion; subsequent deployments omit it.

```bash
python3 scripts/compact-sqlite-catalog.py \
  --database /path/to/dealscanner.db \
  --cleanup-trigger goserver/internal/models/sql/listing_catalog_cleanup.sql \
  --offline
python3 scripts/test-sqlite-catalog-compaction.py
```

Keep `sqlite-compact-state.sql` and `sqlite-compact-evidence.sql` beside the tool,
and both model trigger SQL files together. The tool refuses to switch if the
result is still 1 GiB or larger. This bounds the migration result, not the future
size of a legitimately growing catalogue.

Requires Python SQLite with FTS5, a local filesystem and sufficient free space for
the compact copy and index sorting. Inspect the retained original before removing
or archiving it. Do not replace a database while a scanner process still has it
open. Restart the existing service and verify readiness after maintenance.

The `listing_catalog_cleanup` database trigger prevents the original retention
leak by deleting derived catalogue data in the same transaction as its parent
listing. It is installed by normal migrations and by this repair tool; search
index deletion still goes through the existing document triggers.
