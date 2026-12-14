#!/bin/sh
set -eu

# Runs after `restic-backup run` finishes (whenever BEFORE_HOOKS succeeded),
# even if a backup, forget, or snapshots step failed.
# Enable in /etc/restic/restic.env with:
#   AFTER_HOOKS="/etc/restic/hooks/post-backup.sh"
# BACKUP_STATUS is set to "ok", "warning" (partial backup), or "failed".

echo "Running post-backup hook (status: ${BACKUP_STATUS:-unknown})"
