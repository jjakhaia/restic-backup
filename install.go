package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

//go:embed config/restic.env config/hooks/pre-backup.sh config/hooks/post-backup.sh systemd/restic-backup.service systemd/restic-backup.timer
var assets embed.FS

const (
	binPath     = "/usr/local/bin/restic-backup"
	unitDir     = "/etc/systemd/system"
	serviceName = "restic-backup.service"
	timerName   = "restic-backup.timer"
)

var dropinPath = filepath.Join(unitDir, timerName+".d", "schedule.conf")

type calendarValidator func(ctx context.Context, schedule string) error
type systemctlRunner func(ctx context.Context, args ...string) error

func requireRoot() error {
	if os.Geteuid() != 0 {
		return errors.New("please run as root (sudo)")
	}
	return nil
}

// runInstall dispatches `install [restic|files]`. Without a target it installs
// restic and files without enabling the timer.
func runInstall(ctx context.Context, configPath string, args []string) error {
	if len(args) > 1 {
		return errors.New("usage: install [restic|files]")
	}

	target := ""
	if len(args) == 1 {
		target = args[0]
	}
	if target != "" && target != "restic" && target != "files" {
		return fmt.Errorf("unknown install target %q (want restic or files)", target)
	}
	if err := requireRoot(); err != nil {
		return err
	}

	switch target {
	case "restic":
		return installRestic(ctx)
	case "files":
		return installFiles(ctx, configPath)
	default:
		if err := installRestic(ctx); err != nil {
			return err
		}
		return installFiles(ctx, configPath)
	}
}

// installFiles installs the binary, the config and starter hook scripts (only if
// missing), the systemd units and the schedule drop-in. systemd is reloaded
// only if a unit or the drop-in actually changed.
func installFiles(ctx context.Context, configPath string) error {
	absConfig, err := filepath.Abs(configPath)
	if err != nil {
		return err
	}

	self, err := os.Executable()
	if err != nil {
		return err
	}
	selfInfo, selfErr := os.Stat(self)
	dstInfo, dstErr := os.Stat(binPath)
	if selfErr != nil || dstErr != nil || !os.SameFile(selfInfo, dstInfo) {
		bin, err := os.ReadFile(self)
		if err != nil {
			return err
		}
		if _, err := installFile(binPath, bin, 0o755); err != nil {
			return err
		}
	}

	if err := os.MkdirAll(filepath.Dir(absConfig), 0o700); err != nil {
		return err
	}
	if err := checkSafeDirTree(filepath.Dir(absConfig), os.Geteuid()); err != nil {
		return err
	}
	if fi, err := os.Lstat(absConfig); err == nil {
		if err := checkConfigFileInfo(absConfig, fi, os.Geteuid()); err != nil {
			return err
		}
		fmt.Println("    kept     ", absConfig)
	} else if errors.Is(err, os.ErrNotExist) {
		env, err := assets.ReadFile("config/restic.env")
		if err != nil {
			return err
		}
		if _, err := installFile(absConfig, env, 0o600); err != nil {
			return err
		}
	} else {
		return err
	}

	if err := installHookTemplates(filepath.Join(filepath.Dir(absConfig), "hooks"), os.Geteuid()); err != nil {
		return err
	}

	serviceTpl, err := assets.ReadFile("systemd/" + serviceName)
	if err != nil {
		return err
	}
	service, err := formatServiceUnit(serviceTpl, absConfig)
	if err != nil {
		return err
	}
	timer, err := assets.ReadFile("systemd/" + timerName)
	if err != nil {
		return err
	}

	units := []struct {
		name string
		data []byte
	}{
		{serviceName, service},
		{timerName, timer},
	}

	unitsChanged := false
	for _, u := range units {
		changed, err := installFile(filepath.Join(unitDir, u.name), u.data, 0o644)
		if err != nil {
			return err
		}
		unitsChanged = unitsChanged || changed
	}

	scheduleChanged, err := applySchedule(ctx, absConfig)
	if err != nil {
		return err
	}
	return reloadIfChanged(ctx, unitsChanged || scheduleChanged)
}

func installHookTemplates(hooksDir string, euid int) error {
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		return err
	}
	if err := checkSafeDirTree(hooksDir, euid); err != nil {
		return err
	}
	for _, name := range []string{"pre-backup.sh", "post-backup.sh"} {
		dst := filepath.Join(hooksDir, name)
		if _, err := os.Lstat(dst); err == nil {
			fmt.Println("    kept     ", dst)
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		data, err := assets.ReadFile("config/hooks/" + name)
		if err != nil {
			return err
		}
		if _, err := installFile(dst, data, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func formatServiceUnit(template []byte, configPath string) ([]byte, error) {
	if configPath == defaultConfigPath {
		return template, nil
	}
	for i := 0; i < len(configPath); i++ {
		if c := configPath[i]; c < 0x20 || c == 0x7f {
			return nil, fmt.Errorf("invalid config path %q: contains control character", configPath)
		}
	}
	needle := binPath + " run"
	src := string(template)
	if !strings.Contains(src, needle) {
		return nil, fmt.Errorf("embedded %s missing %q", serviceName, needle)
	}
	replacement := binPath + " -config " + systemdQuote(configPath) + " run"
	return []byte(strings.ReplaceAll(src, needle, replacement)), nil
}

func systemdQuote(s string) string {
	escaped := strings.ReplaceAll(s, "%", "%%")
	escaped = strings.ReplaceAll(escaped, "$", "$$")
	if !strings.ContainsAny(s, " \t\"'\\;%$") {
		return escaped
	}
	escaped = strings.ReplaceAll(escaped, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

// runSchedule applies BACKUP_SCHEDULE and reloads systemd if it changed.
func runSchedule(ctx context.Context, configPath string) error {
	if err := requireRoot(); err != nil {
		return err
	}
	changed, err := applySchedule(ctx, configPath)
	if err != nil {
		return err
	}
	return reloadIfChanged(ctx, changed)
}

// runEnable applies BACKUP_SCHEDULE from configPath, enables and starts the
// systemd timer, and prints the next scheduled run.
func runEnable(ctx context.Context, configPath string) error {
	if err := requireRoot(); err != nil {
		return err
	}
	return enableTimerWith(ctx, configPath, unitDir, dropinPath, validateCalendar, systemctl)
}

// applySchedule writes BACKUP_SCHEDULE into the timer drop-in, or removes the
// drop-in if it is empty. It reports whether anything changed.
func applySchedule(ctx context.Context, configPath string) (bool, error) {
	return applyScheduleTo(ctx, configPath, dropinPath, validateCalendar)
}

func applyScheduleTo(ctx context.Context, configPath, targetDropin string, validate calendarValidator) (bool, error) {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return false, err
	}

	schedule := cfg["BACKUP_SCHEDULE"]
	if schedule == "" {
		err := os.Remove(targetDropin)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		fmt.Println("    removed  ", targetDropin, "(BACKUP_SCHEDULE not set, using timer default)")
		return true, nil
	}

	if err := validate(ctx, schedule); err != nil {
		return false, err
	}
	content := "[Timer]\nOnCalendar=\nOnCalendar=" + schedule + "\n"
	return installFile(targetDropin, []byte(content), 0o644)
}

func validateCalendar(ctx context.Context, schedule string) error {
	if strings.ContainsAny(schedule, "\r\n") {
		return fmt.Errorf("invalid BACKUP_SCHEDULE %q: contains newline", schedule)
	}
	if strings.HasPrefix(strings.TrimSpace(schedule), "-") {
		return fmt.Errorf("invalid BACKUP_SCHEDULE %q: must not start with '-'", schedule)
	}
	bin, err := lookPathSafe("systemd-analyze")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("systemd-analyze not found in PATH: %w", err)
		}
		return fmt.Errorf("systemd-analyze: %w", err)
	}
	out, err := exec.CommandContext(ctx, bin, "calendar", "--", schedule).CombinedOutput()
	if err != nil {
		return fmt.Errorf("invalid BACKUP_SCHEDULE %q: %s", schedule, strings.TrimSpace(string(out)))
	}
	return nil
}

func enableTimerWith(ctx context.Context, configPath, targetUnitDir, targetDropin string, validate calendarValidator, runSystemctl systemctlRunner) error {
	for _, name := range []string{serviceName, timerName} {
		p := filepath.Join(targetUnitDir, name)
		if _, err := os.Stat(p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%s is not installed (run `restic-backup install files` first)", p)
			}
			return err
		}
	}

	scheduleChanged, err := applyScheduleTo(ctx, configPath, targetDropin, validate)
	if err != nil {
		return err
	}
	if scheduleChanged {
		fmt.Println("==> Reloading systemd")
		if err := runSystemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
		if err := runSystemctl(ctx, "try-restart", timerName); err != nil {
			return err
		}
	}

	fmt.Printf("==> Enabling and starting %s\n", timerName)
	if err := runSystemctl(ctx, "enable", "--now", timerName); err != nil {
		return err
	}
	return runSystemctl(ctx, "list-timers", timerName, "--no-pager")
}

// reloadIfChanged reloads systemd and restarts the timer (only if it is
// already running) when units changed, then shows the next run time.
func reloadIfChanged(ctx context.Context, changed bool) error {
	if changed {
		fmt.Println("==> Reloading systemd")
		if err := systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
		if err := systemctl(ctx, "try-restart", timerName); err != nil {
			return err
		}
	} else {
		fmt.Println("==> systemd units unchanged, no reload needed")
	}
	return systemctl(ctx, "list-timers", timerName, "--no-pager")
}

func systemctl(ctx context.Context, args ...string) error {
	bin, err := lookPathSafe("systemctl")
	if err != nil {
		return fmt.Errorf("systemctl %v: %w", args, err)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl %v: %w", args, err)
	}
	return nil
}

// installFile writes data to dst with the given mode, but only if the
// content or mode differs. It writes to a temp file and renames it, so a
// running binary at dst is not disturbed. It reports whether dst changed.
func installFile(dst string, data []byte, mode os.FileMode) (bool, error) {
	if fi, err := os.Lstat(dst); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm() == mode {
		ownerOK := true
		if os.Geteuid() == 0 {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				ownerOK = st.Uid == 0
			}
		}
		if ownerOK {
			if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, data) {
				fmt.Println("    unchanged", dst)
				return false, nil
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { //nolint:gosec // G301: system directories like /usr/local/bin and /etc/systemd/system/*.d require 0755; private dirs are created 0700 beforehand
		return false, err
	}

	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return false, err
	}
	fmt.Println("    installed", dst)
	return true, nil
}
