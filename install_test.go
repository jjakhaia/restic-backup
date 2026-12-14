package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestVerifySHA256(t *testing.T) {
	data := []byte("restic")
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	sums := []byte(strings.ToUpper(hexSum) + " *restic_0.18.0_linux_amd64.bz2\n" +
		"deadbeef  restic_0.18.0_linux_arm64.bz2\n")

	if err := verifySHA256(data, sums, "restic_0.18.0_linux_amd64.bz2"); err != nil {
		t.Errorf("valid checksum: %v", err)
	}
	if err := verifySHA256(data, sums, "restic_0.18.0_linux_arm64.bz2"); err == nil {
		t.Error("expected mismatch error")
	}
	if err := verifySHA256(data, sums, "missing.bz2"); err == nil {
		t.Error("expected not-found error")
	}
}

func TestInstallFileReportsChanges(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "nested", "dir", "unit")

	for i, tc := range []struct {
		data    string
		mode    os.FileMode
		changed bool
	}{
		{"a", 0o644, true},  // new file (also creates parent dirs)
		{"a", 0o644, false}, // same content and mode
		{"a", 0o600, true},  // mode differs
		{"b", 0o600, true},  // content differs
	} {
		changed, err := installFile(dst, []byte(tc.data), tc.mode)
		if err != nil {
			t.Fatal(err)
		}
		if changed != tc.changed {
			t.Errorf("step %d: changed = %v, want %v", i, changed, tc.changed)
		}
	}

	// Symlink at dst must not be treated as unchanged and must be replaced by a regular file.
	symTarget := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(symTarget, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	symDst := filepath.Join(t.TempDir(), "unit-link")
	if err := os.Symlink(symTarget, symDst); err != nil {
		t.Fatal(err)
	}
	changed, err := installFile(symDst, []byte("b"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Error("expected symlink at dst to report changed=true and be replaced")
	}
	lfi, err := os.Lstat(symDst)
	if err != nil {
		t.Fatal(err)
	}
	if !lfi.Mode().IsRegular() {
		t.Errorf("expected regular file after installFile, got mode %v", lfi.Mode())
	}
}

func TestFormatServiceUnit(t *testing.T) {
	tpl := []byte("[Service]\nExecStart=/usr/local/bin/restic-backup run\n")

	got, err := formatServiceUnit(tpl, defaultConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(tpl) {
		t.Errorf("default path changed template: %s", got)
	}

	got, err = formatServiceUnit(tpl, "/etc/restic/custom.env")
	if err != nil {
		t.Fatal(err)
	}
	if want := "ExecStart=/usr/local/bin/restic-backup -config /etc/restic/custom.env run\n"; !strings.Contains(string(got), want) {
		t.Errorf("got %s, want %s", got, want)
	}

	got, err = formatServiceUnit(tpl, "/etc/restic/my 100%.env")
	if err != nil {
		t.Fatal(err)
	}
	if want := `ExecStart=/usr/local/bin/restic-backup -config "/etc/restic/my 100%%.env" run`; !strings.Contains(string(got), want) {
		t.Errorf("got %s, want %s", got, want)
	}

	got, err = formatServiceUnit(tpl, `/etc/restic/it's $VAR\${OTHER}.env`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `ExecStart=/usr/local/bin/restic-backup -config "/etc/restic/it's $$VAR\\$${OTHER}.env" run`; !strings.Contains(string(got), want) {
		t.Errorf("got %s, want %s", got, want)
	}

	if _, err := formatServiceUnit(tpl, "/etc/restic/bad\npath.env"); err == nil {
		t.Error("expected error for config path with newline")
	}
	if _, err := formatServiceUnit(tpl, "/etc/restic/bad\x00path.env"); err == nil {
		t.Error("expected error for config path with control character")
	}
}

func TestApplyScheduleTo(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "restic.env")
	dropin := filepath.Join(dir, "restic-backup.timer.d", "schedule.conf")

	accept := func(_ context.Context, s string) error { return nil }
	reject := func(_ context.Context, s string) error { return errors.New("bad calendar: " + s) }

	// Empty schedule when drop-in doesn't exist is a no-op.
	if err := os.WriteFile(cfgPath, []byte("RESTIC_REPOSITORY=/backup/restic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := applyScheduleTo(context.Background(), cfgPath, dropin, accept)
	if err != nil || changed {
		t.Fatalf("empty/missing: changed=%v err=%v", changed, err)
	}

	// Valid schedule writes drop-in and is idempotent.
	if err := os.WriteFile(cfgPath, []byte("BACKUP_SCHEDULE=\"*-*-* 03:30:00\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err = applyScheduleTo(context.Background(), cfgPath, dropin, accept)
	if err != nil || !changed {
		t.Fatalf("create: changed=%v err=%v", changed, err)
	}
	data, err := os.ReadFile(dropin)
	if err != nil {
		t.Fatal(err)
	}
	if want := "[Timer]\nOnCalendar=\nOnCalendar=*-*-* 03:30:00\n"; string(data) != want {
		t.Errorf("dropin = %q, want %q", data, want)
	}

	changed, err = applyScheduleTo(context.Background(), cfgPath, dropin, accept)
	if err != nil || changed {
		t.Fatalf("idempotent: changed=%v err=%v", changed, err)
	}

	// Clearing schedule removes the drop-in.
	if err := os.WriteFile(cfgPath, []byte("BACKUP_SCHEDULE=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err = applyScheduleTo(context.Background(), cfgPath, dropin, accept)
	if err != nil || !changed {
		t.Fatalf("remove: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(dropin); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected dropin removed, stat err = %v", err)
	}

	// Invalid schedule surfaces validator error.
	if err := os.WriteFile(cfgPath, []byte("BACKUP_SCHEDULE=bogus\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := applyScheduleTo(context.Background(), cfgPath, dropin, reject); err == nil || !strings.Contains(err.Error(), "bad calendar: bogus") {
		t.Errorf("unexpected error for invalid schedule: %v", err)
	}

	// Newline and leading-dash flags in schedule are rejected by validateCalendar.
	if err := validateCalendar(context.Background(), "*-*-* 02:00:00\nExecStart=/bin/sh"); err == nil {
		t.Error("expected newline rejection in validateCalendar")
	}
	for _, flag := range []string{"--version", "-h", " --help"} {
		if err := validateCalendar(context.Background(), flag); err == nil {
			t.Errorf("expected flag rejection in validateCalendar for %q", flag)
		}
	}
}

func TestRunInstallTargetValidation(t *testing.T) {
	ctx := context.Background()
	cfgPath := filepath.Join(t.TempDir(), "restic.env")

	for _, target := range []string{"bogus", "enable"} {
		if err := runInstall(ctx, cfgPath, []string{target}); err == nil || !strings.Contains(err.Error(), "unknown install target") {
			t.Errorf("target %q: got err=%v, want unknown install target error", target, err)
		}
	}
	if err := runInstall(ctx, cfgPath, []string{"restic", "files"}); err == nil || !strings.Contains(err.Error(), "usage: install [restic|files]") {
		t.Errorf("got err=%v, want usage error", err)
	}
}

func TestEnableTimerWith(t *testing.T) {
	accept := func(_ context.Context, _ string) error { return nil }
	reject := func(_ context.Context, s string) error { return errors.New("bad calendar: " + s) }

	t.Run("missing unit files", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "restic.env")
		if err := os.WriteFile(cfgPath, []byte("RESTIC_REPOSITORY=/backup/restic\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		unitDir := filepath.Join(dir, "systemd")
		if err := os.MkdirAll(unitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(unitDir, serviceName), []byte("[Unit]\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var calls [][]string
		runner := func(_ context.Context, args ...string) error {
			calls = append(calls, args)
			return nil
		}

		err := enableTimerWith(context.Background(), cfgPath, unitDir, filepath.Join(unitDir, timerName+".d", "schedule.conf"), accept, runner)
		if err == nil || !strings.Contains(err.Error(), "install files") {
			t.Fatalf("got err=%v, want error mentioning install files", err)
		}
		if len(calls) != 0 {
			t.Fatalf("expected 0 systemctl calls, got %v", calls)
		}
	})

	t.Run("installed units and empty schedule", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "restic.env")
		if err := os.WriteFile(cfgPath, []byte("RESTIC_REPOSITORY=/backup/restic\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		unitDir := filepath.Join(dir, "systemd")
		if err := os.MkdirAll(unitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{serviceName, timerName} {
			if err := os.WriteFile(filepath.Join(unitDir, name), []byte("[Unit]\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		var calls [][]string
		runner := func(_ context.Context, args ...string) error {
			calls = append(calls, args)
			return nil
		}

		if err := enableTimerWith(context.Background(), cfgPath, unitDir, filepath.Join(unitDir, timerName+".d", "schedule.conf"), accept, runner); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := [][]string{
			{"enable", "--now", timerName},
			{"list-timers", timerName, "--no-pager"},
		}
		if !slices.EqualFunc(calls, want, slices.Equal) {
			t.Fatalf("systemctl calls = %v, want %v", calls, want)
		}
	})

	t.Run("schedule changed reloads before enable", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "restic.env")
		if err := os.WriteFile(cfgPath, []byte("BACKUP_SCHEDULE=\"*-*-* 03:30:00\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		unitDir := filepath.Join(dir, "systemd")
		if err := os.MkdirAll(unitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{serviceName, timerName} {
			if err := os.WriteFile(filepath.Join(unitDir, name), []byte("[Unit]\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		dropin := filepath.Join(unitDir, timerName+".d", "schedule.conf")

		var calls [][]string
		runner := func(_ context.Context, args ...string) error {
			calls = append(calls, args)
			return nil
		}

		if err := enableTimerWith(context.Background(), cfgPath, unitDir, dropin, accept, runner); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if _, err := os.Stat(dropin); err != nil {
			t.Fatalf("expected dropin written: %v", err)
		}
		want := [][]string{
			{"daemon-reload"},
			{"try-restart", timerName},
			{"enable", "--now", timerName},
			{"list-timers", timerName, "--no-pager"},
		}
		if !slices.EqualFunc(calls, want, slices.Equal) {
			t.Fatalf("systemctl calls = %v, want %v", calls, want)
		}
	})

	t.Run("invalid schedule aborts before systemctl", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "restic.env")
		if err := os.WriteFile(cfgPath, []byte("BACKUP_SCHEDULE=bogus\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		unitDir := filepath.Join(dir, "systemd")
		if err := os.MkdirAll(unitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{serviceName, timerName} {
			if err := os.WriteFile(filepath.Join(unitDir, name), []byte("[Unit]\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		var calls [][]string
		runner := func(_ context.Context, args ...string) error {
			calls = append(calls, args)
			return nil
		}

		err := enableTimerWith(context.Background(), cfgPath, unitDir, filepath.Join(unitDir, timerName+".d", "schedule.conf"), reject, runner)
		if err == nil || !strings.Contains(err.Error(), "bad calendar: bogus") {
			t.Fatalf("got err=%v, want bad calendar error", err)
		}
		if len(calls) != 0 {
			t.Fatalf("expected 0 systemctl calls, got %v", calls)
		}
	})

	t.Run("enable failure stops before list-timers", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "restic.env")
		if err := os.WriteFile(cfgPath, []byte("RESTIC_REPOSITORY=/backup/restic\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		unitDir := filepath.Join(dir, "systemd")
		if err := os.MkdirAll(unitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{serviceName, timerName} {
			if err := os.WriteFile(filepath.Join(unitDir, name), []byte("[Unit]\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		var calls [][]string
		enableErr := errors.New("systemctl enable failed")
		runner := func(_ context.Context, args ...string) error {
			calls = append(calls, args)
			if len(args) > 0 && args[0] == "enable" {
				return enableErr
			}
			return nil
		}

		err := enableTimerWith(context.Background(), cfgPath, unitDir, filepath.Join(unitDir, timerName+".d", "schedule.conf"), accept, runner)
		if !errors.Is(err, enableErr) {
			t.Fatalf("got err=%v, want %v", err, enableErr)
		}
		want := [][]string{
			{"enable", "--now", timerName},
		}
		if !slices.EqualFunc(calls, want, slices.Equal) {
			t.Fatalf("systemctl calls = %v, want %v", calls, want)
		}
	})
}
