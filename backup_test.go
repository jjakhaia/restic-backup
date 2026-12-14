package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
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
	t.Setenv("RESTIC_INSECURE_NO_PASSWORD", "")
	t.Setenv("HOOK_INHERIT_SECRETS", "")

	t.Run("unencrypted_explicit_opt_in_default_keep_last", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
RESTIC_INSECURE_NO_PASSWORD=true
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
			{"--insecure-no-password", "backup", "--tag=a", "--tag=bkp", "--", "/var/www/a"},
			{"--insecure-no-password", "backup", "--tag=etc", "--tag=bkp", "--", "/etc"},
			{"--insecure-no-password", "forget", "--keep-within=30d", "--keep-last=1", "--prune", "--tag=bkp"},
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
			{"backup", "--tag=etc", "--tag=bkp", "--", "/etc"},
			{"forget", "--keep-within=30d", "--prune", "--tag=bkp"},
			{"snapshots"},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Errorf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("continues_on_fatal_error_and_skips_forget", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
RESTIC_INSECURE_NO_PASSWORD=true
BACKUP_DIRS="/bad /good"
`)
		var calls [][]string
		runner := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			calls = append(calls, args)
			if args[1] == "backup" && args[len(args)-1] == "/bad" {
				return errors.New("boom")
			}
			return nil
		}
		err := runBackupWith(context.Background(), cfgPath, runner)
		if err == nil {
			t.Fatal("expected error")
		}
		want := [][]string{
			{"--insecure-no-password", "backup", "--tag=bad", "--tag=bkp", "--", "/bad"},
			{"--insecure-no-password", "backup", "--tag=good", "--tag=bkp", "--", "/good"},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Errorf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("partial_backup_exit_3_still_forgets_and_returns_warning", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
RESTIC_INSECURE_NO_PASSWORD=true
BACKUP_DIRS="/var/www /etc"
`)
		var calls [][]string
		runner := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			calls = append(calls, args)
			if args[1] == "backup" && args[len(args)-1] == "/var/www" {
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

	t.Run("dash_prefixed_backup_dir_uses_double_dash", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
RESTIC_PASSWORD=secret
BACKUP_DIRS="-weird:weird"
`)
		var calls [][]string
		runner := func(_ context.Context, _ []string, _ io.Reader, args ...string) error {
			calls = append(calls, args)
			return nil
		}
		if err := runBackupWith(context.Background(), cfgPath, runner); err != nil {
			t.Fatal(err)
		}
		want := []string{"backup", "--tag=weird", "--tag=bkp", "--", "-weird"}
		if !reflect.DeepEqual(calls[0], want) {
			t.Errorf("backup args = %v, want %v", calls[0], want)
		}
	})

	t.Run("fails_closed_without_password_or_opt_in", func(t *testing.T) {
		cfgPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nBACKUP_DIRS=/etc\n")
		if err := runBackupWith(context.Background(), cfgPath, nil); err == nil || !strings.Contains(err.Error(), "RESTIC_INSECURE_NO_PASSWORD") {
			t.Errorf("expected fail-closed password error, got %v", err)
		}

		badOptIn := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nRESTIC_INSECURE_NO_PASSWORD=maybe\nBACKUP_DIRS=/etc\n")
		if err := runBackupWith(context.Background(), badOptIn, nil); err == nil || !strings.Contains(err.Error(), "RESTIC_INSECURE_NO_PASSWORD") {
			t.Errorf("expected invalid RESTIC_INSECURE_NO_PASSWORD error, got %v", err)
		}
	})

	t.Run("missing_required_config", func(t *testing.T) {
		noRepo := writeTestEnv(t, "BACKUP_DIRS=/etc\n")
		if err := runBackupWith(context.Background(), noRepo, nil); err == nil {
			t.Error("expected error when RESTIC_REPOSITORY is unset")
		}
		noDirs := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nRESTIC_INSECURE_NO_PASSWORD=true\n")
		if err := runBackupWith(context.Background(), noDirs, nil); err == nil {
			t.Error("expected error when BACKUP_DIRS is unset")
		}
	})
}

func TestRunInitAndExecWith(t *testing.T) {
	t.Setenv("RESTIC_PASSWORD", "")
	t.Setenv("RESTIC_PASSWORD_FILE", "")
	t.Setenv("RESTIC_PASSWORD_COMMAND", "")
	t.Setenv("RESTIC_INSECURE_NO_PASSWORD", "")

	noPwPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\n")
	if err := runInitWith(context.Background(), noPwPath, nil); err == nil {
		t.Error("expected runInitWith to fail closed without password or opt-in")
	}
	if err := runExecWith(context.Background(), noPwPath, []string{"snapshots"}, nil); err == nil {
		t.Error("expected runExecWith to fail closed without password or opt-in")
	}

	cfgPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nRESTIC_INSECURE_NO_PASSWORD=true\n")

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
	t.Setenv("RESTIC_INSECURE_NO_PASSWORD", "")
	t.Setenv("HOOK_INHERIT_SECRETS", "")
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
RESTIC_INSECURE_NO_PASSWORD=true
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
RESTIC_INSECURE_NO_PASSWORD=true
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
RESTIC_INSECURE_NO_PASSWORD=true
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
RESTIC_INSECURE_NO_PASSWORD=true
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
RESTIC_INSECURE_NO_PASSWORD=true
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
RESTIC_INSECURE_NO_PASSWORD=true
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

		cfgPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nRESTIC_INSECURE_NO_PASSWORD=true\nBACKUP_DIRS=/etc\nAFTER_HOOKS="+okScript+"\n")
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

		cfgFailPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nRESTIC_INSECURE_NO_PASSWORD=true\nBACKUP_DIRS=/etc\nBEFORE_HOOKS="+failScript+"\n")
		if err := runBackupWith(context.Background(), cfgFailPath, runRestic); err == nil {
			t.Error("expected error from failing before hook script")
		}
	})

	t.Run("canceled_context_still_runs_after_hooks", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
RESTIC_INSECURE_NO_PASSWORD=true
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
RESTIC_INSECURE_NO_PASSWORD=true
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
RESTIC_INSECURE_NO_PASSWORD=true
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

		cfgPath := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nRESTIC_INSECURE_NO_PASSWORD=true\nBACKUP_DIRS=/etc\nBEFORE_HOOKS=/hooks/pre.sh\nLOCK_FILE="+lockPath+"\n")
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

	t.Run("hook_secrets_scrubbed_by_default_and_opt_in", func(t *testing.T) {
		cfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=rest:https://user:pass@backup.example.com/repo
HTTPS_PROXY=http://u:p@proxy:8080
RESTIC_PASSWORD=super-secret
RESTIC_REPOSITORY_FILE=/etc/restic/repo
AWS_SECRET_ACCESS_KEY=aws-secret
AWS_SHARED_CREDENTIALS_FILE=/etc/aws/creds
B2_APPLICATION_KEY=b2-secret
RCLONE_CONFIG_REMOTE_PASS=rclone-secret
SSH_AUTH_SOCK=/tmp/ssh.sock
CUSTOM_API_KEY=api-secret
CUSTOM_VAR=visible
BACKUP_DIRS=/etc
BEFORE_HOOKS=/hooks/pre.sh
AFTER_HOOKS=/hooks/post.sh
`)
		var beforeEnv, afterEnv, resticEnv []string
		runRestic := func(_ context.Context, env []string, _ io.Reader, args ...string) error {
			if resticEnv == nil {
				resticEnv = env
			}
			return nil
		}
		runHook := func(_ context.Context, env []string, path string) error {
			if path == "/hooks/pre.sh" {
				beforeEnv = env
			} else {
				afterEnv = env
			}
			return nil
		}
		if err := runBackupWithHooks(context.Background(), cfgPath, runRestic, runHook); err != nil {
			t.Fatal(err)
		}
		if v, ok := envValue(resticEnv, "RESTIC_PASSWORD"); !ok || v != "super-secret" {
			t.Errorf("restic should still receive RESTIC_PASSWORD, got (%q, %v)", v, ok)
		}
		scrubbedKeys := []string{
			"RESTIC_REPOSITORY",
			"HTTPS_PROXY",
			"RESTIC_PASSWORD",
			"RESTIC_REPOSITORY_FILE",
			"AWS_SECRET_ACCESS_KEY",
			"AWS_SHARED_CREDENTIALS_FILE",
			"B2_APPLICATION_KEY",
			"RCLONE_CONFIG_REMOTE_PASS",
			"SSH_AUTH_SOCK",
			"CUSTOM_API_KEY",
		}
		for _, env := range [][]string{beforeEnv, afterEnv} {
			for _, secretKey := range scrubbedKeys {
				if _, ok := envValue(env, secretKey); ok {
					t.Errorf("hook env unexpectedly leaked %s", secretKey)
				}
			}
			if v, ok := envValue(env, "CUSTOM_VAR"); !ok || v != "visible" {
				t.Errorf("hook env missing CUSTOM_VAR, got (%q, %v)", v, ok)
			}
		}
		if v, ok := envValue(afterEnv, "BACKUP_STATUS"); !ok || v != "ok" {
			t.Errorf("after hook missing BACKUP_STATUS=ok, got (%q, %v)", v, ok)
		}

		// Non-credential RESTIC_REPOSITORY and HTTPS_PROXY remain visible to hooks.
		plainCfgPath := writeTestEnv(t, `
RESTIC_REPOSITORY=/backup/restic
HTTPS_PROXY=http://proxy:8080
RESTIC_PASSWORD=super-secret
BACKUP_DIRS=/etc
BEFORE_HOOKS=/hooks/pre.sh
`)
		var plainEnv []string
		if err := runBackupWithHooks(context.Background(), plainCfgPath, runRestic, func(_ context.Context, env []string, _ string) error {
			plainEnv = env
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if v, ok := envValue(plainEnv, "RESTIC_REPOSITORY"); !ok || v != "/backup/restic" {
			t.Errorf("hook env missing plain RESTIC_REPOSITORY, got (%q, %v)", v, ok)
		}
		if v, ok := envValue(plainEnv, "HTTPS_PROXY"); !ok || v != "http://proxy:8080" {
			t.Errorf("hook env missing plain HTTPS_PROXY, got (%q, %v)", v, ok)
		}

		optInPath := writeTestEnv(t, `
RESTIC_REPOSITORY=rest:https://user:pass@backup.example.com/repo
HTTPS_PROXY=http://u:p@proxy:8080
RESTIC_PASSWORD=super-secret
RESTIC_REPOSITORY_FILE=/etc/restic/repo
AWS_SECRET_ACCESS_KEY=aws-secret
AWS_SHARED_CREDENTIALS_FILE=/etc/aws/creds
B2_APPLICATION_KEY=b2-secret
RCLONE_CONFIG_REMOTE_PASS=rclone-secret
SSH_AUTH_SOCK=/tmp/ssh.sock
CUSTOM_API_KEY=api-secret
HOOK_INHERIT_SECRETS=true
BACKUP_DIRS=/etc
BEFORE_HOOKS=/hooks/pre.sh
`)
		var inheritedEnv []string
		if err := runBackupWithHooks(context.Background(), optInPath, runRestic, func(_ context.Context, env []string, _ string) error {
			inheritedEnv = env
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, secretKey := range scrubbedKeys {
			if _, ok := envValue(inheritedEnv, secretKey); !ok {
				t.Errorf("expected %s when HOOK_INHERIT_SECRETS=true", secretKey)
			}
		}

		badHookOpt := writeTestEnv(t, "RESTIC_REPOSITORY=/backup/restic\nRESTIC_PASSWORD=s\nHOOK_INHERIT_SECRETS=bogus\nBACKUP_DIRS=/etc\n")
		if err := runBackupWithHooks(context.Background(), badHookOpt, runRestic, runHook); err == nil {
			t.Error("expected error for invalid HOOK_INHERIT_SECRETS")
		}
	})
}

func TestValidateHookExecutable(t *testing.T) {
	euid := os.Geteuid()

	if err := validateHookExecutable("relative/hook.sh", euid); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("expected absolute path error, got %v", err)
	}

	dir := t.TempDir()
	hookPath := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateHookExecutable(hookPath, euid); err != nil {
		t.Errorf("valid hook rejected: %v", err)
	}

	// Group-writable hook rejected.
	if err := os.Chmod(hookPath, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := validateHookExecutable(hookPath, euid); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Errorf("expected writable hook error, got %v", err)
	}
	_ = os.Chmod(hookPath, 0o755)

	// Non-executable hook rejected.
	if err := os.Chmod(hookPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validateHookExecutable(hookPath, euid); err == nil || !strings.Contains(err.Error(), "not executable") {
		t.Errorf("expected not-executable error, got %v", err)
	}
	_ = os.Chmod(hookPath, 0o755)

	// Directory instead of regular file rejected.
	subDir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateHookExecutable(subDir, euid); err == nil || !strings.Contains(err.Error(), "regular") {
		t.Errorf("expected regular file error, got %v", err)
	}

	// Writable parent directory rejected.
	writableDir := filepath.Join(dir, "writable")
	if err := os.Mkdir(writableDir, 0o777); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(writableDir, 0o777)
	inWritable := filepath.Join(writableDir, "hook.sh")
	if err := os.WriteFile(inWritable, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateHookExecutable(inWritable, euid); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Errorf("expected writable directory error, got %v", err)
	}

	// Non-root owner rejected when euid == 0 (unless running tests as uid 0).
	if euid != 0 {
		if err := validateHookExecutable(hookPath, 0); err == nil || !strings.Contains(err.Error(), "owned by root") {
			t.Errorf("expected root ownership error for euid 0, got %v", err)
		}
	}

	// Writable grandparent/ancestor directory (non-sticky 0777 above a 0755 child dir) rejected.
	grandParent := filepath.Join(dir, "grand")
	if err := os.Mkdir(grandParent, 0o777); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(grandParent, 0o777)
	safeChild := filepath.Join(grandParent, "safechild")
	if err := os.Mkdir(safeChild, 0o755); err != nil {
		t.Fatal(err)
	}
	inGrandWritable := filepath.Join(safeChild, "hook.sh")
	if err := os.WriteFile(inGrandWritable, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateHookExecutable(inGrandWritable, euid); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Errorf("expected writable ancestor error, got %v", err)
	}

	// Symlinked parent directory pointing to a writable directory rejected.
	symParent := filepath.Join(dir, "symparent")
	if err := os.Symlink(writableDir, symParent); err != nil {
		t.Fatal(err)
	}
	if err := validateHookExecutable(filepath.Join(symParent, "hook.sh"), euid); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Errorf("expected writable symlink target dir error, got %v", err)
	}

	// Symlink loop rejected.
	loopA := filepath.Join(dir, "loopA")
	loopB := filepath.Join(dir, "loopB")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	if err := validateHookExecutable(loopA, euid); err == nil || !strings.Contains(err.Error(), "symbolic links") {
		t.Errorf("expected symlink loop error, got %v", err)
	}
}

func TestLookPathSafeForEUID(t *testing.T) {
	dir := t.TempDir()
	pathDir := filepath.Join(dir, "pathbin")
	trustedDir := filepath.Join(dir, "trustedbin")
	if err := os.MkdirAll(pathDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(trustedDir, 0o755); err != nil {
		t.Fatal(err)
	}

	pathBin := filepath.Join(pathDir, "mytool")
	if err := os.WriteFile(pathBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", pathDir)

	// euid == 0 ignores PATH and returns exec.ErrNotFound when absent from trustedDirs.
	if _, err := lookPathSafeForEUID("mytool", 0, []string{trustedDir}); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("expected exec.ErrNotFound for root when absent from trustedDirs, got %v", err)
	}

	// euid == 0 rejects non-root-owned binary found inside trustedDirs.
	if os.Geteuid() != 0 {
		trustedBin := filepath.Join(trustedDir, "mytool")
		if err := os.WriteFile(trustedBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := lookPathSafeForEUID("mytool", 0, []string{trustedDir}); err == nil || !strings.Contains(err.Error(), "owned by root") {
			t.Errorf("expected root ownership error for binary in trustedDirs, got %v", err)
		}
	}

	// Non-root resolves via PATH and validates permissions.
	if euid := os.Geteuid(); euid != 0 {
		got, err := lookPathSafeForEUID("mytool", euid, nil)
		if err != nil || got != pathBin {
			t.Fatalf("lookPathSafeForEUID(non-root) = (%q, %v), want (%q, nil)", got, err, pathBin)
		}
		if err := os.Chmod(pathBin, 0o775); err != nil {
			t.Fatal(err)
		}
		if _, err := lookPathSafeForEUID("mytool", euid, nil); err == nil || !strings.Contains(err.Error(), "writable") {
			t.Errorf("expected writable binary error for non-root, got %v", err)
		}
	}
}
