# Security Policy

## Supported Versions

Only the latest release and the `main` branch receive security fixes.

| Version | Supported |
| --- | --- |
| `main` / latest release | Yes |
| Older releases | No |

## Reporting a Vulnerability

Please do **not** open a public GitHub issue for security vulnerabilities.

Report vulnerabilities privately through GitHub Security Advisories on `jjakhaia/restic-backup`:
- Go to the repository's **Security** tab -> **Advisories** -> **Report a vulnerability**.

When reporting, please include as much of the following as possible:
- `restic-backup` version (`restic-backup version`) and `restic` version
- Operating system and systemd setup (including relevant unit drop-ins, with secrets redacted)
- Clear reproduction steps or proof of concept
- Potential impact and suggested remediation, if any

## Built-in Security Controls

`restic-backup` is designed to run unattended as `root` and enforces:
- **Fail-closed encryption:** Refuses to run without `RESTIC_PASSWORD`, `RESTIC_PASSWORD_FILE`, or `RESTIC_PASSWORD_COMMAND` unless `RESTIC_INSECURE_NO_PASSWORD=true` is explicitly set in the config file.
- **Strict file & path checks:** Rejects symlinks (`O_NOFOLLOW`) and group/world-writable or untrusted ownership on config files, lock files, hook executables, ancestor directories, and custom OpenPGP keyrings.
- **Safe binary resolution:** Resolves executables (`restic`, `systemctl`, `systemd-analyze`) from trusted system directories when running as `root`.
- **Hook secret scrubbing:** Removes password and cloud credential environment variables from `BEFORE_HOOKS`/`AFTER_HOOKS` by default (`HOOK_INHERIT_SECRETS=false`).
- **Verified downloads:** Enforces HTTPS (including redirects), bounded reads, and OpenPGP + SHA256 verification when installing `restic` or running `install.sh`.
- **Systemd hardening:** Runs the service unit with `NoNewPrivileges=true`, `PrivateTmp=true`, and `PrivateDevices=true`.
