package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// acquireLock takes a non-blocking exclusive advisory flock on path and returns
// an unlock function. The lock file is intentionally kept on disk to avoid
// flock/unlink races.
func acquireLock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("locking %s: %w", path, err)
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
// explicit path; otherwise a per-repository lock is placed in /run (or
// os.TempDir() if /run does not exist or is not writable).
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

	if fi, err := os.Stat("/run"); err == nil && fi.IsDir() {
		unlock, err := acquireLock(filepath.Join("/run", name))
		if err == nil {
			return unlock, nil
		}
		if !errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EROFS) {
			return nil, err
		}
	}
	return acquireLock(filepath.Join(os.TempDir(), name))
}
