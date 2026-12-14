package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var afterHookShutdownTimeout = 30 * time.Second

type partialBackupError struct {
	err error
}

func (e *partialBackupError) Error() string { return e.err.Error() }
func (e *partialBackupError) Unwrap() error { return e.err }
func (e *partialBackupError) ExitCode() int { return 3 }

type resticRunner func(ctx context.Context, env []string, stdin io.Reader, args ...string) error
type hookRunner func(ctx context.Context, env []string, path string) error

func execRestic(ctx context.Context, env []string, stdin io.Reader, args ...string) error {
	cmd := exec.CommandContext(ctx, "restic", args...)
	cmd.Env = env
	cmd.Stdin = stdin
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("restic %v: %w", args, err)
	}
	return nil
}

func execHook(ctx context.Context, env []string, path string) error {
	if err := validateHookExecutable(path, os.Geteuid()); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func checkSafeOwner(path string, fi os.FileInfo, euid int) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if euid == 0 && st.Uid != 0 {
		return fmt.Errorf("%s must be owned by root (uid 0, got uid %d)", path, st.Uid)
	}
	if euid != 0 && st.Uid != uint32(euid) && st.Uid != 0 {
		return fmt.Errorf("%s must be owned by uid %d or root (got uid %d)", path, euid, st.Uid)
	}
	return nil
}

func checkSafeDir(dir string, euid int) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("directory %s has insecure writable permissions %04o", dir, perm)
	}
	return checkSafeOwner(dir, fi, euid)
}

func validateHookExecutable(path string, euid int) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("hook %q must be an absolute path", path)
	}
	lfi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("hook %s: %w", path, err)
	}
	if err := checkSafeDir(filepath.Dir(path), euid); err != nil {
		return fmt.Errorf("hook %s: %w", path, err)
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		if err := checkSafeOwner(path, lfi, euid); err != nil {
			return fmt.Errorf("hook %s: %w", path, err)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("hook %s: %w", path, err)
		}
		if err := checkSafeDir(filepath.Dir(resolved), euid); err != nil {
			return fmt.Errorf("hook %s target: %w", path, err)
		}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("hook %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("hook %s must be a regular executable file", path)
	}
	perm := fi.Mode().Perm()
	if perm&0o022 != 0 {
		return fmt.Errorf("hook %s has insecure writable permissions %04o", path, perm)
	}
	if perm&0o111 == 0 {
		return fmt.Errorf("hook %s is not executable (mode %04o)", path, perm)
	}
	if err := checkSafeOwner(path, fi, euid); err != nil {
		return fmt.Errorf("hook %s: %w", path, err)
	}
	return nil
}

func isSensitiveEnvKey(key string) bool {
	k := strings.ToUpper(key)
	switch k {
	case "RESTIC_PASSWORD",
		"RESTIC_PASSWORD_FILE",
		"RESTIC_PASSWORD_COMMAND",
		"RESTIC_REST_USERNAME",
		"RESTIC_REST_PASSWORD",
		"AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_SESSION_TOKEN",
		"B2_ACCOUNT_ID",
		"B2_ACCOUNT_KEY",
		"AZURE_ACCOUNT_NAME",
		"AZURE_ACCOUNT_KEY",
		"AZURE_ACCOUNT_SAS",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"OS_PASSWORD",
		"OS_APPLICATION_CREDENTIAL_SECRET",
		"OS_AUTH_TOKEN",
		"ST_KEY",
		"ST_AUTH",
		"RCLONE_CONFIG_PASS",
		"GITHUB_TOKEN":
		return true
	}
	for _, suffix := range []string{"_PASSWORD", "_SECRET", "_SECRET_KEY", "_TOKEN", "_API_KEY", "_PRIVATE_KEY"} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

func hookEnviron(cfg Config, baseEnv []string) ([]string, error) {
	inherit, err := cfg.hookInheritSecrets()
	if err != nil {
		return nil, err
	}
	if inherit {
		return baseEnv, nil
	}
	out := make([]string, 0, len(baseEnv))
	for _, entry := range baseEnv {
		k, _, _ := strings.Cut(entry, "=")
		if !isSensitiveEnvKey(k) {
			out = append(out, entry)
		}
	}
	return out, nil
}

func withEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return append(out, prefix+value)
}

func resticArgs(cfg Config, args ...string) ([]string, error) {
	allowInsecure, err := cfg.allowInsecureNoPassword()
	if err != nil {
		return nil, err
	}
	if cfg.hasPassword() {
		return append([]string(nil), args...), nil
	}
	if !allowInsecure {
		return nil, errors.New("no repository password configured: set RESTIC_PASSWORD, RESTIC_PASSWORD_FILE, or RESTIC_PASSWORD_COMMAND, or set RESTIC_INSECURE_NO_PASSWORD=true to explicitly allow an unencrypted repository")
	}
	out := make([]string, 0, len(args)+1)
	out = append(out, "--insecure-no-password")
	return append(out, args...), nil
}

func isPartialBackupError(err error) bool {
	var exitErr interface{ ExitCode() int }
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 3
}

func loadResticConfig(configPath string) (Config, error) {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return nil, err
	}
	if cfg.effectiveEnv("RESTIC_REPOSITORY") == "" {
		return nil, errors.New("RESTIC_REPOSITORY is not set")
	}
	allowInsecure, err := cfg.allowInsecureNoPassword()
	if err != nil {
		return nil, err
	}
	if !cfg.hasPassword() && !allowInsecure {
		return nil, errors.New("no repository password configured: set RESTIC_PASSWORD, RESTIC_PASSWORD_FILE, or RESTIC_PASSWORD_COMMAND, or set RESTIC_INSECURE_NO_PASSWORD=true to explicitly allow an unencrypted repository")
	}
	return cfg, nil
}

// runBackup backs up every directory as its own snapshot, applies the
// retention policy and lists the snapshots.
func runBackup(ctx context.Context, configPath string) error {
	return runBackupWithHooks(ctx, configPath, execRestic, execHook)
}

func runBackupWith(ctx context.Context, configPath string, run resticRunner) error {
	return runBackupWithHooks(ctx, configPath, run, execHook)
}

func runBackupWithHooks(ctx context.Context, configPath string, run resticRunner, runHook hookRunner) error {
	cfg, err := loadResticConfig(configPath)
	if err != nil {
		return err
	}
	dirs, err := cfg.backupDirs()
	if err != nil {
		return err
	}
	if len(dirs) == 0 {
		return errors.New("BACKUP_DIRS is not set")
	}

	beforeHooks, err := cfg.hooks("BEFORE_HOOKS")
	if err != nil {
		return err
	}
	afterHooks, err := cfg.hooks("AFTER_HOOKS")
	if err != nil {
		return err
	}

	env := cfg.environ()
	hookEnv, err := hookEnviron(cfg, env)
	if err != nil {
		return err
	}

	unlock, err := acquireBackupLock(cfg)
	if err != nil {
		return err
	}
	defer unlock()

	backupTag := cfg.get("BACKUP_TAG", "bkp")
	keepWithin := cfg.get("KEEP_WITHIN", "30d")
	keepLast := cfg.get("KEEP_LAST", "1")

	for _, hook := range beforeHooks {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Printf("==> Running before hook: %s\n", hook)
		if err := runHook(ctx, hookEnv, hook); err != nil {
			return fmt.Errorf("before hook %s: %w", hook, err)
		}
	}

	var fatalErrs []error
	var warnings []error
	for _, d := range dirs {
		if ctx.Err() != nil {
			fatalErrs = append(fatalErrs, ctx.Err())
			break
		}
		fmt.Printf("==> Backing up %s (tag: %s)\n", d.Path, d.Tag)
		args, err := resticArgs(cfg, "backup", "--tag="+d.Tag, "--tag="+backupTag, "--", d.Path)
		if err != nil {
			fatalErrs = append(fatalErrs, err)
			break
		}
		if err := run(ctx, env, nil, args...); err != nil {
			if isPartialBackupError(err) {
				fmt.Fprintf(os.Stderr, "WARNING: %s backed up with warnings (exit code 3: some source files could not be read)\n", d.Path)
				warnings = append(warnings, fmt.Errorf("backup %s: %w", d.Path, err))
			} else {
				fmt.Fprintf(os.Stderr, "ERROR: backing up %s failed: %v\n", d.Path, err)
				fatalErrs = append(fatalErrs, fmt.Errorf("backup %s: %w", d.Path, err))
			}
		}
	}

	status := "ok"
	var runErrs []error
	if len(fatalErrs) > 0 {
		fmt.Fprintln(os.Stderr, "==> Skipping forget/prune because one or more backups failed")
		status = "failed"
		runErrs = append(fatalErrs, warnings...)
	} else {
		fmt.Printf("==> Forgetting snapshots older than %s\n", keepWithin)
		forgetArgs := []string{"forget", "--keep-within=" + keepWithin}
		if keepLast != "0" {
			forgetArgs = append(forgetArgs, "--keep-last="+keepLast)
		}
		forgetArgs = append(forgetArgs, "--prune", "--tag="+backupTag)
		fullForgetArgs, err := resticArgs(cfg, forgetArgs...)
		if err != nil {
			status = "failed"
			runErrs = append(warnings, err)
		} else if err := run(ctx, env, nil, fullForgetArgs...); err != nil {
			status = "failed"
			runErrs = append(warnings, err)
		} else if snapArgs, err := resticArgs(cfg, "snapshots"); err != nil {
			status = "failed"
			runErrs = append(warnings, err)
		} else if err := run(ctx, env, nil, snapArgs...); err != nil {
			status = "failed"
			runErrs = append(warnings, err)
		} else if len(warnings) > 0 {
			status = "warning"
			runErrs = warnings
		}
	}
	if ctx.Err() != nil && status != "failed" {
		status = "failed"
		runErrs = append(runErrs, ctx.Err())
	}

	var afterErrs []error
	if len(afterHooks) > 0 {
		hookCtx := ctx
		var cancelHook context.CancelFunc
		if ctx.Err() != nil {
			// Run cleanup hooks with a bounded detached context so SIGINT/SIGTERM
			// doesn't skip post-backup cleanup after BEFORE_HOOKS succeeded.
			hookCtx, cancelHook = context.WithTimeout(context.WithoutCancel(ctx), afterHookShutdownTimeout)
			defer cancelHook()
		}
		afterEnv := withEnv(hookEnv, "BACKUP_STATUS", status)
		for _, hook := range afterHooks {
			if hookCtx.Err() != nil {
				afterErrs = append(afterErrs, hookCtx.Err())
				break
			}
			fmt.Printf("==> Running after hook: %s\n", hook)
			if err := runHook(hookCtx, afterEnv, hook); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: after hook %s failed: %v\n", hook, err)
				afterErrs = append(afterErrs, fmt.Errorf("after hook %s: %w", hook, err))
			}
		}
	}

	if status == "warning" && len(afterErrs) == 0 {
		return &partialBackupError{err: errors.Join(warnings...)}
	}
	return errors.Join(append(runErrs, afterErrs...)...)
}

// runInit initializes the configured restic repository.
func runInit(ctx context.Context, configPath string) error {
	return runInitWith(ctx, configPath, execRestic)
}

func runInitWith(ctx context.Context, configPath string, run resticRunner) error {
	cfg, err := loadResticConfig(configPath)
	if err != nil {
		return err
	}
	args, err := resticArgs(cfg, "init")
	if err != nil {
		return err
	}
	return run(ctx, cfg.environ(), os.Stdin, args...)
}

// runExec executes an arbitrary restic subcommand with the configured environment
// and password options.
func runExec(ctx context.Context, configPath string, args []string) error {
	return runExecWith(ctx, configPath, args, execRestic)
}

func runExecWith(ctx context.Context, configPath string, args []string, run resticRunner) error {
	if len(args) == 0 {
		return errors.New("usage: exec <restic-args...>")
	}
	cfg, err := loadResticConfig(configPath)
	if err != nil {
		return err
	}
	fullArgs, err := resticArgs(cfg, args...)
	if err != nil {
		return err
	}
	return run(ctx, cfg.environ(), os.Stdin, fullArgs...)
}
