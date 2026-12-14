// restic-backup backs up a list of directories with restic and manages its
// systemd service and timer.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
)

var version = "dev"

const usage = `Usage: restic-backup [-config FILE] <command>

Commands:
  run                Back up BACKUP_DIRS, apply retention, list snapshots
  init               Initialize the configured restic repository
  exec <args...>     Run a restic command with the config environment
  install restic     Download and install restic from GitHub, if it is missing (root)
  install files      Install binary, config, systemd units and schedule;
                     reload systemd only if something changed (root)
  install            Install restic and files (does not enable the timer) (root)
  enable             Apply schedule, enable and start the systemd timer (root)
  schedule           Apply BACKUP_SCHEDULE from the config to the timer (root)
  version            Print version information

Flags:
`

func buildVersion() string {
	v := version
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return v
	}
	if v == "dev" && info.Main.Version != "" && info.Main.Version != "(devel)" {
		v = info.Main.Version
	}
	if v != "dev" {
		return v
	}
	var rev string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return v
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty {
		return fmt.Sprintf("%s (%s, dirty)", v, rev)
	}
	return fmt.Sprintf("%s (%s)", v, rev)
}

func main() {
	configPath := flag.String("config", defaultConfigPath, "path to the env config file")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() < 1 {
		flag.Usage()
		os.Exit(2)
	}

	cmd, args := flag.Arg(0), flag.Args()[1:]
	switch cmd {
	case "install":
		if len(args) > 1 {
			flag.Usage()
			os.Exit(2)
		}
	case "exec":
		if len(args) < 1 {
			flag.Usage()
			os.Exit(2)
		}
	case "run", "init", "enable", "schedule", "version":
		if len(args) > 0 {
			flag.Usage()
			os.Exit(2)
		}
	default:
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch cmd {
	case "run":
		err = runBackup(ctx, *configPath)
	case "init":
		err = runInit(ctx, *configPath)
	case "exec":
		err = runExec(ctx, *configPath, args)
	case "install":
		err = runInstall(ctx, *configPath, args)
	case "enable":
		err = runEnable(ctx, *configPath)
	case "schedule":
		err = runSchedule(ctx, *configPath)
	case "version":
		fmt.Println(buildVersion())
	}

	if err != nil {
		var partial *partialBackupError
		if errors.As(err, &partial) {
			fmt.Fprintln(os.Stderr, "WARNING:", err)
			os.Exit(3)
		}
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		os.Exit(1)
	}
}
