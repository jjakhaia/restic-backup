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
├── config/
│   └── restic.env              -> /etc/restic/          (embedded in the binary)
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

```bash
scp restic-backup server:~/
ssh server

sudo ~/restic-backup install                 # restic (if missing or < 0.17) + all files
sudo nano /etc/restic/restic.env             # set BACKUP_DIRS, password, etc.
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
| `systemd/*.service`, `*.timer` | `/etc/systemd/system/` | if different |
| schedule drop-in | `/etc/systemd/system/restic-backup.timer.d/schedule.conf` | if `BACKUP_SCHEDULE` changed |

Each file is compared with what is already installed. `systemctl daemon-reload` and a timer restart (only if the timer is already running) happen only if a unit or the drop-in actually changed. Re-running it is safe.

To upgrade, copy the new binary to the server and run `sudo ./restic-backup install files`.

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

### Hooks

`BEFORE_HOOKS` and `AFTER_HOOKS` accept space-separated **absolute** paths to executable files (for example `BEFORE_HOOKS="/usr/local/bin/dump-db.sh /etc/restic/hooks/quiesce"`). Paths with spaces can be quoted or backslash-escaped (e.g., `BEFORE_HOOKS="'/opt/my hooks/pre.sh'"`); inline arguments/flags and relative paths are rejected. Every hook, its symlink target (if any), and every ancestor directory must not be group- or world-writable (except root-owned sticky higher ancestors such as `/tmp` for subdirectories), and must be owned by root when `restic-backup` runs as root. Hooks must be directly executable (e.g. `chmod 700` with a `#!/bin/sh` shebang for scripts).

Sensitive credential variables (such as `RESTIC_PASSWORD*`, `RESTIC_REPOSITORY_FILE`, `AWS_*`, `B2_*`, `AZURE_*`, `GITHUB_TOKEN`, `SSH_AUTH_SOCK`, credential-bearing URLs in `RESTIC_REPOSITORY` or `*_PROXY`, and variables ending in `_PASS`, `_PASSWORD`, `_SECRET`, `_SECRET_KEY`, `_TOKEN`, `_API_KEY`, `_PRIVATE_KEY`, `_CREDENTIAL`, `_CREDENTIALS`, or `_SAS`) are scrubbed from hook environments by default. Set `HOOK_INHERIT_SECRETS=true` in the config file if a hook needs them.

- **`BEFORE_HOOKS`**: Run sequentially before any directory is backed up. If a before hook fails, the run aborts immediately—remaining before hooks, backups, retention, and `AFTER_HOOKS` are skipped.
- **`AFTER_HOOKS`**: Run sequentially at the end of the run whenever `BEFORE_HOOKS` succeeded, even if a backup, `forget`, or `snapshots` step failed (including on `SIGINT`/`SIGTERM`, using a 30s cleanup timeout). Each after hook receives `BACKUP_STATUS` set to `ok`, `warning` (partial backup with restic exit code 3), or `failed`. If an after hook fails, the error is logged and remaining `AFTER_HOOKS` still run.
- **Systemd environment**: The service `PATH` includes `/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`, with `CacheDirectoryMode=0700` and `RuntimeDirectoryMode=0700`. Because the unit sets `NoNewPrivileges=true`, `PrivateTmp=true`, and `PrivateDevices=true`, hooks should use `runuser`/`su` instead of `sudo`, and override `PrivateTmp=false` or `PrivateDevices=false` in a service drop-in if they need host `/tmp` sockets or device nodes.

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
