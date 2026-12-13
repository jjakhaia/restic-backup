package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type exitCodeError struct {
	code int
	msg  string
}

func (e exitCodeError) Error() string { return e.msg }
func (e exitCodeError) ExitCode() int { return e.code }

func writeTestEnv(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "restic.env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunBackupWith(t *testing.T) {
	t.Setenv("RESTIC_PASSWORD", "")
	t.Setenv("RESTIC_PASSWORD_FILE", "")
	t.Setenv("RESTIC_PASSWORD_COMMAND", "")

	t.Run("unencrypted_default_keep_last", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS="/var/www/a:a /etc"
`)
		var calls [][]string
		runner := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			calls = append(calls, args)
			return nil
		}
		if err := runBackupWith(context.Background(), cfgPath, runner); err != nil {
			t.Fatal(err)
		}
		want := [][]string{
			{"--insecure-no-password", "backup", "/var/www/a", "--tag", "a", "--tag", "bkp"},
			{"--insecure-no-password", "backup", "/etc", "--tag", "etc", "--tag", "bkp"},
			{"--insecure-no-password", "forget", "--keep-within", "30d", "--keep-last", "1", "--prune", "--tag", "bkp"},
			{"--insecure-no-password", "snapshots"},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Errorf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("encrypted_and_keep_last_zero", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
RESTIC_PASSWORD_FILE=/etc/restic/password
BACKUP_DIRS="/etc"
KEEP_LAST=0
`)
		var calls [][]string
		runner := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			calls = append(calls, args)
			return nil
		}
		if err := runBackupWith(context.Background(), cfgPath, runner); err != nil {
			t.Fatal(err)
		}
		want := [][]string{
			{"backup", "/etc", "--tag", "etc", "--tag", "bkp"},
			{"forget", "--keep-within", "30d", "--prune", "--tag", "bkp"},
			{"snapshots"},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Errorf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("continues_on_fatal_error_and_skips_forget", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS="/bad /good"
`)
		var calls [][]string
		runner := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			calls = append(calls, args)
			if args[1] == "backup" && args[2] == "/bad" {
				return errors.New("boom")
			}
			return nil
		}
		err := runBackupWith(context.Background(), cfgPath, runner)
		if err == nil {
			t.Fatal("expected error")
		}
		want := [][]string{
			{"--insecure-no-password", "backup", "/bad", "--tag", "bad", "--tag", "bkp"},
			{"--insecure-no-password", "backup", "/good", "--tag", "good", "--tag", "bkp"},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Errorf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("partial_backup_exit_3_still_forgets_and_returns_warning", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS="/var/www /etc"
`)
		var calls [][]string
		runner := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			calls = append(calls, args)
			if args[1] == "backup" && args[2] == "/var/www" {
				return exitCodeError{code: 3, msg: "some files unreadable"}
			}
			return nil
		}
		err := runBackupWith(context.Background(), cfgPath, runner)
		if !isPartialBackupError(err) {
			t.Fatalf("expected partial backup error (exit code 3), got %v", err)
		}
		if len(calls) != 4 {
			t.Errorf("expected 4 calls (2 backups + forget + snapshots), got %d: %v", len(calls), calls)
		}
	})

	t.Run("missing_required_config", func(t *testing.T) {
		noRepo := writeTestEnv(t, "BACKUP_DIRS=/etc\n")
		if err := runBackupWith(context.Background(), noRepo, nil); err == nil {
			t.Error("expected error when RESTIC_REPOSITORY is unset")
		}
		noDirs := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\n")
		if err := runBackupWith(context.Background(), noDirs, nil); err == nil {
			t.Error("expected error when BACKUP_DIRS is unset")
		}
	})
}

func TestRunInitAndExecWith(t *testing.T) {
	t.Setenv("RESTIC_PASSWORD", "")
	t.Setenv("RESTIC_PASSWORD_FILE", "")
	t.Setenv("RESTIC_PASSWORD_COMMAND", "")

	cfgPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\n")

	var gotArgs []string
	runner := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
		gotArgs = args
		return nil
	}

	if err := runInitWith(context.Background(), cfgPath, runner); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotArgs, []string{"--insecure-no-password", "init"}) {
		t.Errorf("init args = %v", gotArgs)
	}

	if err := runExecWith(context.Background(), cfgPath, nil, runner); err == nil {
		t.Error("expected error for empty exec args")
	}
	if err := runExecWith(context.Background(), cfgPath, []string{"snapshots", "--tag", "bkp"}, runner); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotArgs, []string{"--insecure-no-password", "snapshots", "--tag", "bkp"}) {
		t.Errorf("exec args = %v", gotArgs)
	}
}

func TestWithEnv(t *testing.T) {
	base := []string{"A=1", "BACKUP_STATUS=old", "B=2"}
	orig := slices.Clone(base)

	updated := withEnv(base, "BACKUP_STATUS", "ok")
	if !reflect.DeepEqual(base, orig) {
		t.Fatalf("base slice mutated: got %v, want %v", base, orig)
	}
	wantUpdated := []string{"A=1", "B=2", "BACKUP_STATUS=ok"}
	if !reflect.DeepEqual(updated, wantUpdated) {
		t.Errorf("updated = %v, want %v", updated, wantUpdated)
	}

	added := withEnv(base, "NEW_KEY", "val")
	wantAdded := []string{"A=1", "BACKUP_STATUS=old", "B=2", "NEW_KEY=val"}
	if !reflect.DeepEqual(added, wantAdded) {
		t.Errorf("added = %v, want %v", added, wantAdded)
	}
}

func TestRunBackupHooks(t *testing.T) {
	t.Setenv("RESTIC_PASSWORD", "")
	t.Setenv("RESTIC_PASSWORD_FILE", "")
	t.Setenv("RESTIC_PASSWORD_COMMAND", "")
	t.Setenv("BACKUP_STATUS", "")

	envValue := func(env []string, key string) (string, bool) {
		prefix := key + "="
		for _, entry := range env {
			if strings.HasPrefix(entry, prefix) {
				return strings.TrimPrefix(entry, prefix), true
			}
		}
		return "", false
	}

	t.Run("order_and_status_ok", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS=/etc
CUSTOM_VAR=hello
BEFORE_HOOKS="/hooks/pre1.sh /hooks/pre2.sh"
AFTER_HOOKS="/hooks/post1.sh /hooks/post2.sh"
`)
		var events []string
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			events = append(events, "restic:"+args[1])
			return nil
		}
		runHook := func(_ context.Context, env []string, path string) error {
			events = append(events, "hook:"+path)
			if v, ok := envValue(env, "CUSTOM_VAR"); !ok || v != "hello" {
				t.Errorf("hook %s missing CUSTOM_VAR=hello (got %q, %v)", path, v, ok)
			}
			if strings.Contains(path, "pre") {
				if v, ok := envValue(env, "BACKUP_STATUS"); ok && v != "" {
					t.Errorf("before hook %s unexpectedly had BACKUP_STATUS=%q", path, v)
				}
			} else {
				if v, ok := envValue(env, "BACKUP_STATUS"); !ok || v != "ok" {
					t.Errorf("after hook %s BACKUP_STATUS = %q (%v), want ok", path, v, ok)
				}
			}
			return nil
		}

		if err := runBackupWithHooks(context.Background(), cfgPath, runRestic, runHook); err != nil {
			t.Fatal(err)
		}
		want := []string{
			"hook:/hooks/pre1.sh",
			"hook:/hooks/pre2.sh",
			"restic:backup",
			"restic:forget",
			"restic:snapshots",
			"hook:/hooks/post1.sh",
			"hook:/hooks/post2.sh",
		}
		if !reflect.DeepEqual(events, want) {
			t.Errorf("events = %v, want %v", events, want)
		}
	})

	t.Run("before_hook_failure_aborts", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS=/etc
BEFORE_HOOKS="/hooks/pre1.sh /hooks/pre2.sh /hooks/pre3.sh"
AFTER_HOOKS="/hooks/post1.sh"
`)
		var events []string
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			events = append(events, "restic:"+args[1])
			return nil
		}
		runHook := func(_ context.Context, _ []string, path string) error {
			events = append(events, "hook:"+path)
			if path == "/hooks/pre2.sh" {
				return errors.New("pre2 failed")
			}
			return nil
		}

		err := runBackupWithHooks(context.Background(), cfgPath, runRestic, runHook)
		if err == nil || !strings.Contains(err.Error(), "pre2 failed") {
			t.Fatalf("expected pre2 failure error, got %v", err)
		}
		want := []string{"hook:/hooks/pre1.sh", "hook:/hooks/pre2.sh"}
		if !reflect.DeepEqual(events, want) {
			t.Errorf("events = %v, want %v", events, want)
		}
	})

	t.Run("partial_backup_warning_runs_after_hooks", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS=/var/www
AFTER_HOOKS="/hooks/post.sh"
`)
		var gotStatus string
		var events []string
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			events = append(events, "restic:"+args[1])
			if args[1] == "backup" {
				return exitCodeError{code: 3, msg: "some files unreadable"}
			}
			return nil
		}
		runHook := func(_ context.Context, env []string, path string) error {
			events = append(events, "hook:"+path)
			gotStatus, _ = envValue(env, "BACKUP_STATUS")
			return nil
		}

		err := runBackupWithHooks(context.Background(), cfgPath, runRestic, runHook)
		if !isPartialBackupError(err) {
			t.Fatalf("expected partial backup error (exit code 3), got %v", err)
		}
		if gotStatus != "warning" {
			t.Errorf("BACKUP_STATUS = %q, want warning", gotStatus)
		}
		want := []string{"restic:backup", "restic:forget", "restic:snapshots", "hook:/hooks/post.sh"}
		if !reflect.DeepEqual(events, want) {
			t.Errorf("events = %v, want %v", events, want)
		}
	})

	t.Run("fatal_backup_failure_runs_after_hooks", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS=/bad
AFTER_HOOKS="/hooks/post.sh"
`)
		var gotStatus string
		var events []string
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			events = append(events, "restic:"+args[1])
			return errors.New("backup boom")
		}
		runHook := func(_ context.Context, env []string, path string) error {
			events = append(events, "hook:"+path)
			gotStatus, _ = envValue(env, "BACKUP_STATUS")
			return nil
		}

		err := runBackupWithHooks(context.Background(), cfgPath, runRestic, runHook)
		if err == nil || !strings.Contains(err.Error(), "backup boom") {
			t.Fatalf("expected backup boom error, got %v", err)
		}
		if gotStatus != "failed" {
			t.Errorf("BACKUP_STATUS = %q, want failed", gotStatus)
		}
		want := []string{"restic:backup", "hook:/hooks/post.sh"}
		if !reflect.DeepEqual(events, want) {
			t.Errorf("events = %v, want %v", events, want)
		}
	})

	t.Run("forget_failure_runs_after_hooks", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS=/etc
AFTER_HOOKS="/hooks/post.sh"
`)
		var gotStatus string
		var events []string
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			events = append(events, "restic:"+args[1])
			if args[1] == "forget" {
				return errors.New("forget boom")
			}
			return nil
		}
		runHook := func(_ context.Context, env []string, path string) error {
			events = append(events, "hook:"+path)
			gotStatus, _ = envValue(env, "BACKUP_STATUS")
			return nil
		}

		err := runBackupWithHooks(context.Background(), cfgPath, runRestic, runHook)
		if err == nil || !strings.Contains(err.Error(), "forget boom") {
			t.Fatalf("expected forget boom error, got %v", err)
		}
		if gotStatus != "failed" {
			t.Errorf("BACKUP_STATUS = %q, want failed", gotStatus)
		}
		want := []string{"restic:backup", "restic:forget", "hook:/hooks/post.sh"}
		if !reflect.DeepEqual(events, want) {
			t.Errorf("events = %v, want %v", events, want)
		}
	})

	t.Run("after_hook_failure_continues_remaining_after_hooks", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS=/etc
AFTER_HOOKS="/hooks/post1.sh /hooks/post2.sh"
`)
		var hookCalls []string
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			return nil
		}
		runHook := func(_ context.Context, _ []string, path string) error {
			hookCalls = append(hookCalls, path)
			if path == "/hooks/post1.sh" {
				return errors.New("post1 boom")
			}
			return nil
		}

		err := runBackupWithHooks(context.Background(), cfgPath, runRestic, runHook)
		if err == nil || !strings.Contains(err.Error(), "post1 boom") {
			t.Fatalf("expected post1 boom error, got %v", err)
		}
		want := []string{"/hooks/post1.sh", "/hooks/post2.sh"}
		if !reflect.DeepEqual(hookCalls, want) {
			t.Errorf("hookCalls = %v, want %v", hookCalls, want)
		}
	})

	t.Run("exec_hook_real_script", func(t *testing.T) {
		dir := t.TempDir()
		outFile := filepath.Join(dir, "hook.out")
		okScript := filepath.Join(dir, "ok.sh")
		failScript := filepath.Join(dir, "fail.sh")

		okBody := "#!/bin/sh\nprintf '%s:%s\\n' \"$RESTIC_REPOSITORY\" \"$BACKUP_STATUS\" > \"" + outFile + "\"\n"
		if err := os.WriteFile(okScript, []byte(okBody), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(failScript, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		cfgPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nBACKUP_DIRS=/etc\nAFTER_HOOKS="+okScript+"\n")
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			return nil
		}
		if err := runBackupWith(context.Background(), cfgPath, runRestic); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "/backup/restic:ok\n" {
			t.Errorf("script output = %q, want %q", string(got), "/backup/restic:ok\n")
		}

		cfgFailPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nBACKUP_DIRS=/etc\nBEFORE_HOOKS="+failScript+"\n")
		if err := runBackupWith(context.Background(), cfgFailPath, runRestic); err == nil {
			t.Error("expected error from failing before hook script")
		}
	})

	t.Run("canceled_context_still_runs_after_hooks", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS=/etc
BEFORE_HOOKS=/hooks/pre.sh
AFTER_HOOKS=/hooks/post.sh
`)
		ctx, cancel := context.WithCancel(context.Background())
		var events []string
		var hookCtxAlive bool
		var gotStatus string

		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			events = append(events, "restic:"+args[1])
			cancel()
			return context.Canceled
		}
		runHook := func(hctx context.Context, env []string, path string) error {
			events = append(events, "hook:"+path)
			if path == "/hooks/post.sh" {
				hookCtxAlive = hctx.Err() == nil
				gotStatus, _ = envValue(env, "BACKUP_STATUS")
			}
			return nil
		}

		err := runBackupWithHooks(ctx, cfgPath, runRestic, runHook)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if !hookCtxAlive {
			t.Error("expected after-hook context to remain active on shutdown")
		}
		if gotStatus != "failed" {
			t.Errorf("BACKUP_STATUS = %q, want failed", gotStatus)
		}
		want := []string{"hook:/hooks/pre.sh", "restic:backup", "hook:/hooks/post.sh"}
		if !reflect.DeepEqual(events, want) {
			t.Errorf("events = %v, want %v", events, want)
		}
	})

	t.Run("invalid_hook_flag_aborts_before_running", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS=/etc
BEFORE_HOOKS="/hooks/pre.sh --flag"
`)
		called := false
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			called = true
			return nil
		}
		runHook := func(_ context.Context, _ []string, path string) error {
			called = true
			return nil
		}

		err := runBackupWithHooks(context.Background(), cfgPath, runRestic, runHook)
		if err == nil || !strings.Contains(err.Error(), "--flag") {
			t.Fatalf("expected flag validation error, got %v", err)
		}
		if called {
			t.Error("expected no hooks or restic calls when BEFORE_HOOKS is invalid")
		}
	})

	t.Run("partial_backup_exit_code_vs_after_hook_error", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
BACKUP_DIRS=/var/www
AFTER_HOOKS=/hooks/post.sh
`)
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			if args[1] == "backup" {
				return exitCodeError{code: 3, msg: "unreadable"}
			}
			return nil
		}

		err := runBackupWithHooks(context.Background(), cfgPath, runRestic, func(_ context.Context, _ []string, _ string) error {
			return nil
		})
		var partial *partialBackupError
		if !errors.As(err, &partial) {
			t.Fatalf("expected *partialBackupError when after hooks succeed, got %T (%v)", err, err)
		}

		err = runBackupWithHooks(context.Background(), cfgPath, runRestic, func(_ context.Context, _ []string, _ string) error {
			return errors.New("post failed")
		})
		if err == nil || errors.As(err, &partial) {
			t.Fatalf("did not expect *partialBackupError when after hook fails, got %v", err)
		}
	})

	t.Run("concurrent_lock_blocks_second_run", func(t *testing.T) {
		lockPath := filepath.Join(t.TempDir(), "run.lock")
		unlock, err := acquireLock(lockPath)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()

		cfgPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nBACKUP_DIRS=/etc\nBEFORE_HOOKS=/hooks/pre.sh\nLOCK_FILE="+lockPath+"\n")
		called := false
		runRestic := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			called = true
			return nil
		}
		runHook := func(_ context.Context, _ []string, _ string) error {
			called = true
			return nil
		}

		err = runBackupWithHooks(context.Background(), cfgPath, runRestic, runHook)
		if err == nil || !strings.Contains(err.Error(), "already in progress") {
			t.Fatalf("expected already-in-progress error, got %v", err)
		}
		if called {
			t.Error("expected locked run not to invoke hooks or restic")
		}
	})
}
