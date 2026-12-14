package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func ensurePrivateDir(dir string, euid int) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil { //nolint:gosec // G703: dir is an internal runtime/cache lock directory validated below
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) { //nolint:gosec // G703: dir is an internal runtime/cache lock directory validated below
		return err
	}
	lfi, err := os.Lstat(dir) //nolint:gosec // G703: dir ownership and 0700 mode are verified immediately below
	if err != nil {
		return err
	}
	if !lfi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if perm := lfi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("lock directory %s has insecure permissions %04o", dir, perm)
	}
	if st, ok := lfi.Sys().(*syscall.Stat_t); ok && !uidMatches(st.Uid, euid) {
		return fmt.Errorf("lock directory %s must be owned by uid %d (got uid %d)", dir, euid, st.Uid)
	}
	return nil
}

// acquireLock takes a non-blocking exclusive advisory flock on path and returns
// an unlock function. The lock file is intentionally kept on disk to avoid
// flock/unlink races.
func acquireLock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil { //nolint:gosec // G703: parent dir tree is verified by checkSafeDirTree below
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	if err := checkSafeDirTree(filepath.Dir(absPath), os.Geteuid()); err != nil {
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // G703: parent dir is verified by checkSafeDirTree and symlinks are rejected via O_NOFOLLOW
	if err != nil {
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("locking %s: not a regular file", path)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		_ = f.Close()
		return nil, fmt.Errorf("locking %s: insecure permissions %04o", path, perm)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && !uidMatches(st.Uid, os.Geteuid()) {
		_ = f.Close()
		return nil, fmt.Errorf("locking %s: owned by uid %d, expected %d", path, st.Uid, os.Geteuid())
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("another restic-backup run is already in progress (lock: %s)", path)
		}
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// acquireBackupLock prevents concurrent restic-backup runs on the same
// repository. LOCK_FILE="none" disables locking; a non-empty LOCK_FILE sets an
// explicit path; otherwise a per-repository lock is placed in a private 0700
// runtime directory (/run/restic-backup for root, $XDG_RUNTIME_DIR/restic-backup,
// os.UserCacheDir()/restic-backup, or a per-UID temp dir otherwise).
func acquireBackupLock(cfg Config) (func(), error) {
	lockPath := cfg["LOCK_FILE"]
	if lockPath == "none" {
		return func() {}, nil
	}
	if lockPath != "" {
		return acquireLock(lockPath)
	}

	sum := sha256.Sum256([]byte(cfg.effectiveEnv("RESTIC_REPOSITORY")))
	name := fmt.Sprintf("restic-backup-%x.lock", sum[:6])
	euid := os.Geteuid()

	if euid == 0 {
		if fi, err := os.Stat("/run"); err == nil && fi.IsDir() {
			dir := "/run/restic-backup"
			if err := ensurePrivateDir(dir, 0); err == nil {
				unlock, err := acquireLock(filepath.Join(dir, name))
				if err == nil {
					return unlock, nil
				}
				if !errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EROFS) {
					return nil, err
				}
			} else if !errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EROFS) {
				return nil, err
			}
		}
	} else if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		dir := filepath.Join(xdg, "restic-backup")
		if err := ensurePrivateDir(dir, euid); err != nil {
			return nil, err
		}
		return acquireLock(filepath.Join(dir, name))
	}

	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		dir := filepath.Join(cacheDir, "restic-backup")
		if err := ensurePrivateDir(dir, euid); err == nil {
			unlock, err := acquireLock(filepath.Join(dir, name))
			if err == nil {
				return unlock, nil
			}
			if !errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EROFS) {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EROFS) {
			return nil, err
		}
	}

	dir := filepath.Join(os.TempDir(), fmt.Sprintf("restic-backup-%d", euid))
	if err := ensurePrivateDir(dir, euid); err != nil {
		return nil, err
	}
	return acquireLock(filepath.Join(dir, name))
}
