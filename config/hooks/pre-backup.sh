#!/bin/sh
set -eu

# Runs before `restic-backup run` starts backing up directories.
# Enable in /etc/restic/restic.env with:
#   BEFORE_HOOKS="/etc/restic/hooks/pre-backup.sh"
# If this script exits non-zero, the backup run is aborted.
# Note: Under systemd this runs as root with NoNewPrivileges=true;
# use `runuser -u <user> -- ...` instead of `sudo` to run as another user.

echo "Running pre-backup hook"
