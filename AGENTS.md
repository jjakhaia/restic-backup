# Repository Standards (`restic-backup`)

This project builds a privileged Linux backup CLI (`restic-backup`) that runs as `root` under systemd. All changes must follow the coding style and security standards below.

## Coding Style

### Go
- Format all Go files with `gofmt` and `goimports` (tabs for indentation, standard import grouping).
- Keep code compliant with `.golangci.yml` (`golangci-lint` v2, including `govet`, `errcheck`, `staticcheck`, `revive`, `errorlint`, `predeclared`, `bodyclose`, `gosec`, `nolintlint`, `misspell`, `unconvert`, `unparam`).
- Wrap returned errors with `%w` when adding context and inspect errors with `errors.Is` / `errors.As`.
- Do not shadow Go predeclared identifiers (`min`, `max`, `new`, `len`, `copy`, etc.).
- Add or update unit tests for new behavior and ensure `go test -race ./...` passes.

### Shell (`install.sh`, `config/hooks/*.sh`)
- Use POSIX `#!/bin/sh` with `set -eu`.
- Quote all parameter and command substitutions (`"$var"`, `"$(cmd)"`).
- Clean up temporary directories with `trap ... EXIT INT TERM`.
- Keep all scripts `shellcheck -S warning` clean.

## Security Standards

Do not weaken or bypass any of these invariants:
- **Fail-closed encryption:** Require a configured restic password mechanism unless `RESTIC_INSECURE_NO_PASSWORD=true` is explicitly set in the config file (never accept security-policy overrides from caller environment variables).
- **File, directory, and symlink safety:** Validate ownership and non-writable permissions (`checkSafeDirTree`, `checkConfigFileInfo`, `validateHookExecutable`) and use `syscall.O_NOFOLLOW` when opening config, lock, and custom keyring files.
- **Trusted binary execution:** Resolve system tools (`restic`, `systemctl`, `systemd-analyze`) via `lookPathSafe` so root executions only use trusted system directories.
- **Hook environment isolation:** Scrub sensitive credential variables from hook environments by default (`HOOK_INHERIT_SECRETS=false`).
- **Transport and artifact verification:** Require HTTPS (including redirects), bound response/decompression sizes with `io.LimitReader`, and cryptographically verify downloads (OpenPGP signature + SHA256).
- **Targeted `nolint` suppressions:** Never disable `gosec` rules globally to silence a single call site. Any `//nolint:gosec` directive must name the specific rule ID (e.g., `G204`, `G304`) and explain the concrete mitigation inline.
- **GitHub Actions least privilege:** Set top-level `permissions: {}` or `contents: read` and grant write permissions only at the job level where strictly required.

## Verification Commands

Run these from the repository root (`backup/`) before finalizing changes:

```sh
gofmt -l .
go vet ./...
go test -race -count=1 ./...
golangci-lint run ./...
govulncheck ./...
shellcheck -S warning install.sh config/hooks/*.sh
```
