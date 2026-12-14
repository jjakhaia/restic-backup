package main

import (
	"os"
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

	t.Run("default_uses_xdg_runtime_dir_private", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("XDG_RUNTIME_DIR fallback only applies to non-root")
		}
		xdg := t.TempDir()
		t.Setenv("XDG_RUNTIME_DIR", xdg)
		cfg := Config{"RESTIC_REPOSITORY": "/backup/restic"}
		unlock, err := acquireBackupLock(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()

		lockDir := filepath.Join(xdg, "restic-backup")
		fi, err := os.Lstat(lockDir)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("lock dir mode = %04o, want 0700", fi.Mode().Perm())
		}
		entries, err := os.ReadDir(lockDir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("expected 1 lock file in %s, got %v (%v)", lockDir, entries, err)
		}
		lfi, err := os.Lstat(filepath.Join(lockDir, entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		if lfi.Mode().Perm() != 0o600 {
			t.Errorf("lock file mode = %04o, want 0600", lfi.Mode().Perm())
		}
	})

	t.Run("falls_back_to_user_cache_dir_before_tmp", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("UserCacheDir fallback test applies to non-root")
		}
		fakeHome := t.TempDir()
		t.Setenv("XDG_RUNTIME_DIR", "")
		t.Setenv("XDG_CACHE_HOME", "")
		t.Setenv("HOME", fakeHome)

		expectedCacheDir, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}

		cfg := Config{"RESTIC_REPOSITORY": "/backup/restic"}
		unlock, err := acquireBackupLock(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()

		lockDir := filepath.Join(expectedCacheDir, "restic-backup")
		fi, err := os.Lstat(lockDir)
		if err != nil {
			t.Fatalf("expected lock dir in %s: %v", lockDir, err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("lock dir mode = %04o, want 0700", fi.Mode().Perm())
		}
	})
}

func TestLockSecurityChecks(t *testing.T) {
	dir := t.TempDir()

	// Refuses symlink at lockPath.
	target := filepath.Join(dir, "target.lock")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	symLock := filepath.Join(dir, "sym.lock")
	if err := os.Symlink(target, symLock); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireLock(symLock); err == nil {
		t.Error("expected acquireLock to refuse symlink")
	}

	// Refuses overly permissive lock file mode.
	permLock := filepath.Join(dir, "perm.lock")
	if err := os.WriteFile(permLock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireLock(permLock); err == nil || !strings.Contains(err.Error(), "insecure permissions") {
		t.Errorf("expected insecure permissions error, got %v", err)
	}

	// ensurePrivateDir creates 0700 dir and refuses symlink or 0755 dir.
	privDir := filepath.Join(dir, "priv")
	if err := ensurePrivateDir(privDir, os.Geteuid()); err != nil {
		t.Fatalf("ensurePrivateDir failed: %v", err)
	}
	symDir := filepath.Join(dir, "symdir")
	if err := os.Symlink(privDir, symDir); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(symDir, os.Geteuid()); err == nil {
		t.Error("expected ensurePrivateDir to refuse symlink")
	}
	badDir := filepath.Join(dir, "baddir")
	if err := os.Mkdir(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(badDir, 0o755)
	if err := ensurePrivateDir(badDir, os.Geteuid()); err == nil || !strings.Contains(err.Error(), "insecure permissions") {
		t.Errorf("expected insecure permissions error for 0755 dir, got %v", err)
	}

	// acquireLock refuses lock file inside a group/world-writable directory.
	writableDir := filepath.Join(dir, "writable")
	if err := os.Mkdir(writableDir, 0o777); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(writableDir, 0o777)
	if _, err := acquireLock(filepath.Join(writableDir, "test.lock")); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Errorf("expected writable directory error for acquireLock, got %v", err)
	}
}
