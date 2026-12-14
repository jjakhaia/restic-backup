# Restic backup

A single Go binary that backs up a list of directories to a restic repository (default `/backup/restic`). It also installs its own systemd service and timer.

`restic-backup run`:

1. Runs any executables in `BEFORE_HOOKS` in order (aborts if any fail)
2. Backs up every directory in `BACKUP_DIRS` as its own snapshot, tagged with its tag and `BACKUP_TAG` (continues through all directories if one fails, and skips retention if any fatal backup error occurs)
3. Forgets snapshots tagged `BACKUP_TAG` older than `KEEP_WITHIN` (while keeping at least `KEEP_LAST` per path) and prunes
4. Lists snapshots
5. Runs any executables in `AFTER_HOOKS` in order with `BACKUP_STATUS` set (`ok`, `warning`, or `failed`)

## Commands

```
restic-backup [-config FILE] <command>

  run                Back up BACKUP_DIRS, apply retention, list snapshots
  init               Initialize the configured restic repository
  exec <args...>     Run a restic command with the config environment
  install restic     Download and install restic from GitHub, if it is missing (root)
  install files      Install binary, config, systemd units and schedule;
                     reload systemd only if something changed (root)
  install            Install restic and files (does not enable the timer) (root)
  enable             Apply schedule, enable and start the systemd timer (root)
  schedule           Apply BACKUP_SCHEDULE from the config to the timer (root)
  version            Print version information
```

`-config` defaults to `/etc/restic/restic.env`.

## Layout

```
backup/
├── main.go                     # Command dispatch
├── config.go                   # Env file parsing
├── backup.go                   # `run`, `init`, `exec`
├── install.go                  # `install files`, `enable`, `schedule`
├── restic.go                   # `install restic` (GitHub download)
├── restic_key.go               # Embedded restic PGP release signing key
├── install.sh                  # Quick download + SHA256-verified installer wrapper
├── config/
│   ├── restic.env              -> /etc/restic/          (embedded in the binary)
│   └── hooks/
│       ├── pre-backup.sh       -> /etc/restic/hooks/    (embedded, kept if present)
│       └── post-backup.sh      -> /etc/restic/hooks/    (embedded, kept if present)
└── systemd/
    ├── restic-backup.service   -> /etc/systemd/system/  (embedded)
    └── restic-backup.timer     -> /etc/systemd/system/  (embedded)
```

## Build

Requires Go 1.23+. The config and unit files are built into the binary, so you only copy one file to the server.

```bash
GOOS=linux GOARCH=amd64 go build -o restic-backup .    # or GOARCH=arm64
go test ./...
```

## Install

### Quick install (GitHub Releases)

With `curl`:

```bash
curl -fsSL https://raw.githubusercontent.com/jjakhaia/restic-backup/main/install.sh | sudo sh
```

Or with `wget`:

```bash
wget -qO- https://raw.githubusercontent.com/jjakhaia/restic-backup/main/install.sh | sudo sh
```

`install.sh` detects `amd64` or `arm64`, downloads the release binary and `SHA256SUMS` into a temporary directory, verifies the SHA256 checksum, runs `restic-backup install`, and cleans up.

To pin a specific release tag or upgrade an existing installation:

```bash
# Pin a release tag
curl -fsSL https://raw.githubusercontent.com/jjakhaia/restic-backup/main/install.sh | sudo VERSION=<tag> sh

# Upgrade binary and systemd units (leaves /etc/restic/restic.env untouched)
curl -fsSL https://raw.githubusercontent.com/jjakhaia/restic-backup/main/install.sh | sudo sh -s -- install files
```

### Manual download (without piping to `sh`)

Download the latest Linux release (`amd64` or `arm64`), verify its SHA256 checksum, and run the installer. To pin a specific release instead of the latest, replace `releases/latest/download` with `releases/download/<tag>`.

With `curl`:

```bash
ARCH=$(uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')
BASE="https://github.com/jjakhaia/restic-backup/releases/latest/download"

curl -fSL --proto '=https' --tlsv1.2 -o "restic-backup_linux_${ARCH}" "${BASE}/restic-backup_linux_${ARCH}"
curl -fSL --proto '=https' --tlsv1.2 -o SHA256SUMS "${BASE}/SHA256SUMS"
sha256sum --ignore-missing -c SHA256SUMS
chmod +x "restic-backup_linux_${ARCH}"
sudo "./restic-backup_linux_${ARCH}" install
rm -f "restic-backup_linux_${ARCH}" SHA256SUMS
```

Or with `wget`:

```bash
ARCH=$(uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')
BASE="https://github.com/jjakhaia/restic-backup/releases/latest/download"

wget --https-only -O "restic-backup_linux_${ARCH}" "${BASE}/restic-backup_linux_${ARCH}"
wget --https-only -O SHA256SUMS "${BASE}/SHA256SUMS"
sha256sum --ignore-missing -c SHA256SUMS
chmod +x "restic-backup_linux_${ARCH}"
sudo "./restic-backup_linux_${ARCH}" install
rm -f "restic-backup_linux_${ARCH}" SHA256SUMS
```

Or, if you built the binary locally, copy it to the server and run `install`:

```bash
scp restic-backup server:~/
ssh server sudo ~/restic-backup install
```

### Configure and enable

```bash
sudo nano /etc/restic/restic.env             # set BACKUP_DIRS, password, storage provider, etc.
sudo restic-backup init                      # initialize the repository once

sudo systemctl start restic-backup.service   # test run
sudo journalctl -u restic-backup.service -f
sudo restic-backup enable                    # enable and start the timer
```

Use `restic-backup exec <args...>` to run ad-hoc repository commands (e.g. `sudo restic-backup exec snapshots` or `sudo restic-backup exec check`) with `/etc/restic/restic.env` loaded automatically.

### `install restic`

If `restic` `0.17+` is already in `PATH`, nothing happens. If `restic` is missing or older than `0.17` (common on distro packages when `--insecure-no-password` is used), it:

1. finds the latest release on GitHub (or uses `RESTIC_VERSION`, e.g. `0.18.1`, if set)
2. downloads `restic_<version>_linux_<arch>.bz2` for the architecture the binary was built for
3. verifies the download against `RESTIC_SHA256` (if set, requires `RESTIC_VERSION`), or downloads `SHA256SUMS` and `SHA256SUMS.asc` and verifies the PGP signature in pure Go using restic's embedded official release signing key (`CF8F 18F2 8445 7597 3F79 D4E1 91A6 868B D3F7 A907`, no `gpgv` required)—or a custom keyring via `RESTIC_GPG_KEYRING` (armored `.asc` or binary `.gpg`, checked for safe ownership and permissions)
4. unpacks it to `/usr/local/bin/restic` and verifies `restic version`

### `install files`

| File | Destination | Overwritten |
|---|---|---|
| the binary itself | `/usr/local/bin/restic-backup` | if different |
| `config/restic.env` | `/etc/restic/restic.env` | **never** (kept if present) |
| `config/hooks/*.sh` | `/etc/restic/hooks/` | **never** (kept if present) |
| `systemd/*.service`, `*.timer` | `/etc/systemd/system/` | if different |
| schedule drop-in | `/etc/systemd/system/restic-backup.timer.d/schedule.conf` | if `BACKUP_SCHEDULE` changed |

Each file is compared with what is already installed. `systemctl daemon-reload` and a timer restart (only if the timer is already running) happen only if a unit or the drop-in actually changed. Re-running it is safe.

To upgrade, run `curl -fsSL https://raw.githubusercontent.com/jjakhaia/restic-backup/main/install.sh | sudo sh -s -- install files` (or download/copy the new binary and run `sudo ./restic-backup install files`).

### `enable`

Verifies that `restic-backup.service` and `restic-backup.timer` are installed, applies `BACKUP_SCHEDULE` from the config if it changed (reloading systemd if needed), enables and starts `restic-backup.timer`, and prints the next scheduled run.

## Configuration

`/etc/restic/restic.env` uses `KEY=VALUE` lines, with optional quotes (`"` supports `\"` and `\\` escapes; `'` is literal) and `#` comments (inline comments must be preceded by whitespace). Every value is also passed to restic as an environment variable, so you can set restic variables like `RESTIC_CACHE_DIR` here too.

| Variable | Description | Default |
|---|---|---|
| `RESTIC_REPOSITORY` | Repository location | **required** |
| `BACKUP_DIRS` | Space-separated `<path>[:<tag>]` list. Without a tag, the directory name is used | **required** |
| `BACKUP_TAG` | Tag added to every snapshot, used for retention | `bkp` |
| `KEEP_WITHIN` | Forget snapshots older than this | `30d` |
| `KEEP_LAST` | Always keep at least this many recent snapshots per path (`0` disables) | `1` |
| `BACKUP_SCHEDULE` | Timer schedule (`OnCalendar` syntax), applied by `schedule` | `*-*-* 02:00:00` |
| `BEFORE_HOOKS` | Space-separated absolute executable paths to run before backups | *(none)* |
| `AFTER_HOOKS` | Space-separated absolute executable paths to run after backups | *(none)* |
| `HOOK_INHERIT_SECRETS` | Pass password/cloud secret env vars to hooks (`true`/`false`) | `false` |
| `RESTIC_INSECURE_NO_PASSWORD` | Explicitly allow unencrypted repositories (`true`/`false`) | `false` |
| `LOCK_FILE` | Overlap lock file path (`none` disables locking) | per-repo in `/run/restic-backup` |

```bash
BACKUP_DIRS="/var/www/example.com:example /var/www/other.example.com/public:other /etc"
```

### Encryption

Repository encryption is **required by default** (`restic-backup` fails closed if none of `RESTIC_PASSWORD`, `RESTIC_PASSWORD_FILE`, or `RESTIC_PASSWORD_COMMAND` are set). Set one of those variables in `/etc/restic/restic.env` (for example `RESTIC_PASSWORD_FILE=/etc/restic/password` with `chmod 600` owned by root; `/etc/restic/restic.env` itself must also be `0600` and owned by root).

To explicitly opt into an unencrypted repository (requires restic `0.17+`), set `RESTIC_INSECURE_NO_PASSWORD=true` in `/etc/restic/restic.env` (environment variables from the caller are ignored for security-policy flags).

### Storage providers

Every key in `/etc/restic/restic.env` is exported to `restic`, so you can configure any backend restic supports by replacing `RESTIC_REPOSITORY` and adding the provider's credential variables (commented templates for each provider are included in `/etc/restic/restic.env`).

- Keep any external credential files (such as `gcs-key.json`, `rclone.conf`, SSH private keys, or password files) owned by `root` with `chmod 600`.
- Run `sudo restic-backup init` once after pointing to a new, uninitialized repository. Provider credentials are automatically scrubbed from hook environments by default (see [Hooks](#hooks)).
- For ad-hoc commands (`init`, `run`, `exec`) against an alternate provider config, pass `-config /path/to/other.env`. The installed systemd service runs a single configured env file.

#### Local / mounted disk

```bash
RESTIC_REPOSITORY=/backup/restic
```

For external or removable disks, see the `RequiresMountsFor=/backup` drop-in note under [Exit codes & mounted disks / monitoring](#exit-codes--mounted-disks--monitoring).

#### Amazon S3 & S3-compatible

Works with Amazon S3 as well as MinIO, Cloudflare R2, Wasabi, DigitalOcean Spaces, Backblaze B2's S3-compatible API, Hetzner Object Storage, and other S3-compatible endpoints.

Amazon S3:

```bash
RESTIC_REPOSITORY=s3:s3.amazonaws.com/bucket-name
AWS_ACCESS_KEY_ID=your-access-key-id
AWS_SECRET_ACCESS_KEY=your-secret-access-key
AWS_DEFAULT_REGION=us-east-1
```

S3-compatible endpoint (for example MinIO, Cloudflare R2, Wasabi, Spaces, B2 S3 API, Hetzner):

```bash
RESTIC_REPOSITORY=s3:https://s3.example.com/bucket-name/prefix
AWS_ACCESS_KEY_ID=your-access-key-id
AWS_SECRET_ACCESS_KEY=your-secret-access-key
AWS_DEFAULT_REGION=us-east-1 # e.g. auto for Cloudflare R2
```

#### Backblaze B2 (native)

```bash
RESTIC_REPOSITORY=b2:bucket-name:path/to/repo
B2_ACCOUNT_ID=your-application-key-id
B2_ACCOUNT_KEY=your-application-key
```

Restic recommends using Backblaze B2's S3-compatible API (configured via `s3:https://...` above) where possible instead of the legacy native `b2:` backend.

#### SFTP (SSH / Hetzner Storage Box / NAS)

```bash
RESTIC_REPOSITORY=sftp:user@host:/path/to/repo
# Or with a custom port and explicit absolute path:
# RESTIC_REPOSITORY=sftp://user@host:2222//absolute/path
```

Because the service runs as `root` with `PrivateTmp=true` (which hides host `/tmp` SSH agent sockets), configure non-interactive SSH key authentication for `root`:

1. Place the SSH private key on the host (`chmod 600`, owned by `root`) and configure host, port, user, and `IdentityFile` in `/root/.ssh/config`.
2. Pre-populate `/root/.ssh/known_hosts` before enabling the timer by testing a connection as root (for example `sudo ssh user@host`) so unattended runs do not hang or fail on host-key verification.

#### Restic REST server

```bash
RESTIC_REPOSITORY=rest:https://host:8000/repo-name/
RESTIC_REST_USERNAME=your-username
RESTIC_REST_PASSWORD=your-password
```

#### Google Cloud Storage (GCS)

```bash
RESTIC_REPOSITORY=gs:bucket-name:/prefix
GOOGLE_PROJECT_ID=your-gcp-project-id
GOOGLE_APPLICATION_CREDENTIALS=/etc/restic/gcs-key.json
```

#### Microsoft Azure Blob Storage

```bash
RESTIC_REPOSITORY=azure:container-name:/prefix
AZURE_ACCOUNT_NAME=your-account-name
AZURE_ACCOUNT_KEY=your-account-key
# Or authenticate with a SAS token instead of AZURE_ACCOUNT_KEY:
# AZURE_ACCOUNT_SAS=your-sas-token
```

#### rclone

```bash
RESTIC_REPOSITORY=rclone:remote-name:path/to/repo
RCLONE_CONFIG=/etc/restic/rclone.conf
# Optional if rclone.conf is encrypted:
# RCLONE_CONFIG_PASS=your-rclone-config-password
```

Ensure the `rclone` binary is installed in a trusted system directory included in the service `PATH` (for example `/usr/local/bin/rclone` or `/usr/bin/rclone`).

### Hooks

`BEFORE_HOOKS` and `AFTER_HOOKS` accept space-separated **absolute** paths to executable files (for example `BEFORE_HOOKS="/usr/local/bin/dump-db.sh /etc/restic/hooks/quiesce"`). Paths with spaces can be quoted or backslash-escaped (e.g., `BEFORE_HOOKS="'/opt/my hooks/pre.sh'"`); inline arguments/flags and relative paths are rejected. Every hook, its symlink target (if any), and every ancestor directory must not be group- or world-writable (except root-owned sticky higher ancestors such as `/tmp` for subdirectories), and must be owned by root when `restic-backup` runs as root. Hooks must be directly executable (e.g. `chmod 700` with a `#!/bin/sh` shebang for scripts).

Sensitive credential variables (such as `RESTIC_PASSWORD*`, `RESTIC_REPOSITORY_FILE`, `AWS_*`, `B2_*`, `AZURE_*`, `GITHUB_TOKEN`, `SSH_AUTH_SOCK`, credential-bearing URLs in `RESTIC_REPOSITORY` or `*_PROXY`, and variables ending in `_PASS`, `_PASSWORD`, `_SECRET`, `_SECRET_KEY`, `_TOKEN`, `_API_KEY`, `_PRIVATE_KEY`, `_CREDENTIAL`, `_CREDENTIALS`, or `_SAS`) are scrubbed from hook environments by default. Set `HOOK_INHERIT_SECRETS=true` in the config file if a hook needs them.

- **`BEFORE_HOOKS`**: Run sequentially before any directory is backed up. If a before hook fails, the run aborts immediately—remaining before hooks, backups, retention, and `AFTER_HOOKS` are skipped.
- **`AFTER_HOOKS`**: Run sequentially at the end of the run whenever `BEFORE_HOOKS` succeeded, even if a backup, `forget`, or `snapshots` step failed (including on `SIGINT`/`SIGTERM`, using a 30s cleanup timeout). Each after hook receives `BACKUP_STATUS` set to `ok`, `warning` (partial backup with restic exit code 3), or `failed`. If an after hook fails, the error is logged and remaining `AFTER_HOOKS` still run.
- **Systemd environment**: The service `PATH` includes `/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`, with `CacheDirectoryMode=0700` and `RuntimeDirectoryMode=0700`. Because the unit sets `NoNewPrivileges=true`, `PrivateTmp=true`, and `PrivateDevices=true`, hooks should use `runuser`/`su` instead of `sudo`, and override `PrivateTmp=false` or `PrivateDevices=false` in a service drop-in if they need host `/tmp` sockets or device nodes.

#### Writing a hook

`restic-backup install` (and `install files`) creates ready-to-edit executable (`0700`) starter scripts with demo `echo` commands at `/etc/restic/hooks/pre-backup.sh` and `/etc/restic/hooks/post-backup.sh` (kept if already present). You can customize them and uncomment `BEFORE_HOOKS` / `AFTER_HOOKS` in `/etc/restic/restic.env`, or create your own scripts following these rules:

1. **Always start scripts with a shebang:** `restic-backup` executes hooks directly (`execve`), not through a shell. Without a first line like `#!/bin/sh` or `#!/bin/bash`, execution fails with `exec format error`.
2. **Use `set -eu` in shell hooks:**
   - `-e` stops the script immediately with a non-zero exit code if any command fails, so a failing `BEFORE_HOOKS` script aborts the backup instead of continuing with a missing or stale dump.
   - `-u` treats unset or misspelled variables as errors instead of expanding them to an empty string.
3. **Set strict ownership and permissions:** Put hooks in a root-owned directory with mode `700` (for example `/etc/restic/hooks`) and make each script `chown root:root` and `chmod 700` (executable, not group- or world-writable).

Example `BEFORE_HOOKS` script (writing a database dump to a fixed path outside any public webroot, with that dump directory included in `BACKUP_DIRS`):

```bash
sudo install -d -m 700 -o root -g root /etc/restic/hooks

sudo tee /etc/restic/hooks/pre-backup.sh >/dev/null <<'EOF'
#!/bin/sh
set -eu

# Runs as root under systemd; use `runuser -u <user> -- ...` instead of `sudo`
# if a command needs to drop privileges (NoNewPrivileges=true is enabled).
install -d -m 700 -o root -g root /var/backups/db
pg_dump -U postgres appdb > /var/backups/db/appdb.sql
EOF
sudo chmod 700 /etc/restic/hooks/pre-backup.sh
```

Example `AFTER_HOOKS` script (cleaning up temporary dumps or reacting to `BACKUP_STATUS`):

```bash
sudo tee /etc/restic/hooks/post-backup.sh >/dev/null <<'EOF'
#!/bin/sh
set -eu

rm -f /var/backups/db/appdb.sql

case "${BACKUP_STATUS:-}" in
  ok) ;;
  warning) echo "backup finished with warnings" >&2 ;;
  failed)  echo "backup failed" >&2 ;;
esac
EOF
sudo chmod 700 /etc/restic/hooks/post-backup.sh
```

Enable the hooks in `/etc/restic/restic.env`:

```bash
BEFORE_HOOKS="/etc/restic/hooks/pre-backup.sh"
AFTER_HOOKS="/etc/restic/hooks/post-backup.sh"
```

Then test through systemd so permissions, `PATH`, and systemd hardening (`NoNewPrivileges=true`, `PrivateTmp=true`, `PrivateDevices=true`) match scheduled timer runs:

```bash
sudo systemctl start --no-block restic-backup.service && sudo journalctl -u restic-backup.service -f
```

### Exit codes & mounted disks / monitoring

- **Exit codes:** `0` on success, `1` on fatal errors, and `3` when all steps succeed except one or more backups had unreadable files (restic exit code `3`). Add `SuccessExitStatus=3` in a service drop-in (`/etc/systemd/system/restic-backup.service.d/status.conf`) if you want systemd to treat partial backups as non-failing.
- **External/mounted backup disk:** Add a drop-in (`/etc/systemd/system/restic-backup.service.d/mounts.conf`) with `RequiresMountsFor=/backup` so backups wait for the mount instead of writing to the root filesystem if the disk is unmounted.
- **Failure alerts:** Add `OnFailure=status-email@%n.service` (or `ExecStartPost=` healthcheck ping such as Healthchecks.io) in a service drop-in so silent timer failures don't go unnoticed.

## Changing the schedule

systemd can't read the timer schedule from the config file. Instead, `schedule` reads `BACKUP_SCHEDULE` and writes it into a drop-in file (`/etc/systemd/system/restic-backup.timer.d/schedule.conf`):

```bash
sudo nano /etc/restic/restic.env             # e.g. BACKUP_SCHEDULE="*-*-* 03:30:00"
sudo restic-backup schedule
```

The expression is checked with `systemd-analyze calendar` first. If `BACKUP_SCHEDULE` is empty, the drop-in is removed and the timer's default (02:00) is used.

## Restoring

`restic-backup` does not wrap `restic restore` in its own subcommand—use `restic-backup exec <args...>` to run `restic` with `/etc/restic/restic.env` (or `-config FILE` placed before `exec`) loaded and `--insecure-no-password` handled automatically. Unlike `run`, `exec` does not run `BEFORE_HOOKS`/`AFTER_HOOKS` or acquire `LOCK_FILE`.

1. **Find the snapshot (or a specific date):** `restic restore` takes a snapshot ID or `latest` rather than a date directly. List snapshots (optionally filtered by a directory tag or date) to get the snapshot `ID` from the first column:

   ```bash
   sudo restic-backup exec snapshots
   sudo restic-backup exec snapshots --tag example
   sudo restic-backup exec snapshots --tag example | grep 2026-12-01
   ```

   Snapshots older than `KEEP_WITHIN` are pruned after backups unless kept by `KEEP_LAST`.

2. **Browse files inside a snapshot (optional):**

   ```bash
   sudo restic-backup exec ls <snapshot-id>
   sudo restic-backup exec ls latest --tag example
   ```

3. **Restore to a staging directory (recommended):**

   ```bash
   sudo restic-backup exec restore <snapshot-id> --target /tmp/restore
   sudo restic-backup exec restore latest --tag example --target /tmp/restore
   ```

   Snapshots preserve full original paths, so `/var/www/example.com/...` is restored to `/tmp/restore/var/www/example.com/...`.

4. **Restore a specific file or subdirectory:**

   ```bash
   sudo restic-backup exec restore <snapshot-id> --target /tmp/restore --include /var/www/example.com/config.php
   ```

5. **Restore in place (overwrites current files):**

   ```bash
   sudo restic-backup exec restore <snapshot-id> --target /
   ```

   Add `--dry-run` (restic `0.17+`) to preview changes before writing, or `--verify` to verify restored files after writing.

On a fresh server without `restic-backup` installed, the repository is a standard restic repository: install `restic`, export `RESTIC_REPOSITORY` along with the password and provider variables from `restic.env`, and run `restic restore` directly.
