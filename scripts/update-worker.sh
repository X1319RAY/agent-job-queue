#!/bin/sh
# Update a Windows worker from Git Bash: same steps as update-worker.ps1
# (wait until idle, stop, swap ajq.exe keeping ajq.exe.old, start like the
# Startup shortcut, roll back if it does not stay up), which this script runs
# so that the two never drift apart. Git Bash's own ps cannot see Windows
# child processes, which the idle check needs.
#
# Usage (Git Bash):
#   sh /c/ajq/update-worker.sh                       # new binary: C:\ajq\ajq-new.exe
#   sh /c/ajq/update-worker.sh --new-exe ~/Downloads/ajq.exe
# Options: --dir DIR (default C:\ajq)  --new-exe FILE  --wait SECONDS (default 1800)  --force
# update-worker.ps1 must be next to this script.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
ps1="$here/update-worker.ps1"
[ -f "$ps1" ] || { echo "update-worker.ps1 not found next to $0" >&2; exit 1; }

# winpath turns /c/ajq or ~/x into C:\ajq for PowerShell.
winpath() {
	if command -v cygpath >/dev/null 2>&1; then cygpath -w "$1"; else printf '%s\n' "$1"; fi
}

dir=""
newexe=""
wait=""
force=""
while [ $# -gt 0 ]; do
	case "$1" in
	--dir) dir=$(winpath "${2:?--dir needs a value}"); shift 2 ;;
	--new-exe) newexe=$(winpath "${2:?--new-exe needs a value}"); shift 2 ;;
	--wait) wait=${2:?--wait needs a value}; shift 2 ;;
	--force) force=1; shift ;;
	-h | --help) sed -n '2,13p' "$0"; exit 0 ;;
	*) echo "unknown option: $1 (see --help)" >&2; exit 2 ;;
	esac
done
case "$wait" in '' | *[!0-9]*) [ -z "$wait" ] || { echo "--wait must be a number of seconds" >&2; exit 2; } ;; esac

set -- -NoProfile -ExecutionPolicy Bypass -File "$(winpath "$ps1")"
[ -n "$dir" ] && set -- "$@" -Dir "$dir"
[ -n "$newexe" ] && set -- "$@" -NewExe "$newexe"
[ -n "$wait" ] && set -- "$@" -WaitSeconds "$wait"
[ -n "$force" ] && set -- "$@" -Force
exec powershell.exe "$@"
