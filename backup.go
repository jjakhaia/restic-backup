package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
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
	cmd := exec.CommandContext(ctx, path)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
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

func resticArgs(cfg Config, args ...string) []string {
	if cfg.hasPassword() {
		return append([]string(nil), args...)
	}
	out := make([]string, 0, len(args)+1)
	out = append(out, "--insecure-no-password")
	return append(out, args...)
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

	unlock, err := acquireBackupLock(cfg)
	if err != nil {
		return err
	}
	defer unlock()

	backupTag := cfg.get("BACKUP_TAG", "bkp")
	keepWithin := cfg.get("KEEP_WITHIN", "30d")
	keepLast := cfg.get("KEEP_LAST", "1")
	env := cfg.environ()

	for _, hook := range beforeHooks {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Printf("==> Running before hook: %s\n", hook)
		if err := runHook(ctx, env, hook); err != nil {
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
		args := resticArgs(cfg, "backup", d.Path, "--tag", d.Tag, "--tag", backupTag)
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
		forgetArgs := []string{"forget", "--keep-within", keepWithin}
		if keepLast != "0" {
			forgetArgs = append(forgetArgs, "--keep-last", keepLast)
		}
		forgetArgs = append(forgetArgs, "--prune", "--tag", backupTag)
		if err := run(ctx, env, nil, resticArgs(cfg, forgetArgs...)...); err != nil {
			status = "failed"
			runErrs = append(warnings, err)
		} else if err := run(ctx, env, nil, resticArgs(cfg, "snapshots")...); err != nil {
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
		afterEnv := withEnv(env, "BACKUP_STATUS", status)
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
	return run(ctx, cfg.environ(), os.Stdin, resticArgs(cfg, "init")...)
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
	return run(ctx, cfg.environ(), os.Stdin, resticArgs(cfg, args...)...)
}
