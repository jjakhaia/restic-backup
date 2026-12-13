package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquireLock(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "nested", "test.lock")

	unlock, err := acquireLock(lockPath)
	if err != nil {
		t.Fatalf("first acquireLock failed: %v", err)
	}

	if _, err := acquireLock(lockPath); err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("expected already-in-progress error, got %v", err)
	}

	unlock()

	unlock2, err := acquireLock(lockPath)
	if err != nil {
		t.Fatalf("acquireLock after unlock failed: %v", err)
	}
	unlock2()
}

func TestAcquireBackupLock(t *testing.T) {
	t.Run("disabled_with_none", func(t *testing.T) {
		cfg := Config{"LOCK_FILE": "none"}
		u1, err := acquireBackupLock(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer u1()
		u2, err := acquireBackupLock(cfg)
		if err != nil {
			t.Fatalf("second lock with LOCK_FILE=none failed: %v", err)
		}
		u2()
	})

	t.Run("explicit_lock_file", func(t *testing.T) {
		cfg := Config{"LOCK_FILE": filepath.Join(t.TempDir(), "custom.lock")}
		u1, err := acquireBackupLock(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer u1()
		if _, err := acquireBackupLock(cfg); err == nil || !strings.Contains(err.Error(), "already in progress") {
			t.Fatalf("expected lock contention error, got %v", err)
		}
	})
}
