#!/bin/sh
# Update a Windows worker from Git Bash. This runs update-worker.ps1 (which
# must be next to this file), so both do exactly the same: wait until the
# worker is idle, stop it, swap ajq.exe (keeping ajq.exe.old), start it
# hidden, and roll back if it does not stay up. Git Bash's own ps cannot see
# Windows child processes, which the idle check needs.
#
# Nothing about your machine is built in: give the install folder with --dir
# or AJQ_DIR (keep your values in your own wrapper or ~/.bashrc, not in this
# repository). Git Bash paths such as /c/... are converted.
#   sh update-worker.sh --dir /c/path/to/ajq
#   AJQ_DIR=/c/path/to/ajq sh update-worker.sh --new-exe ~/Downloads/ajq.exe
#   AJQ_DIR=/c/path/to/ajq ./scripts/update-worker.sh --build    # build and update in one go
#
# Options (environment variable in brackets):
#   --dir DIR        folder holding ajq.exe [AJQ_DIR] (required)
#   --config FILE    worker config [AJQ_WORKER_CONFIG] (default DIR/worker.json)
#   --log-dir DIR    where worker-<time>.log goes [AJQ_WORKER_LOG_DIR] (default DIR/data)
#   --new-exe FILE   the new binary (default DIR/ajq-new.exe)
#   --build          build the new binary first from this checkout (needs Go)
#   --release V      use dist/release/V/ajq_V_windows_amd64.exe (scripts/build-release.sh V)
#   --wait SECONDS   how long to wait for a running job (default 1800)
#   --force          stop the worker even if a job is still running after the wait
set -eu

here=$(cd "$(dirname "$0")" && pwd)
ps1="$here/update-worker.ps1"
[ -f "$ps1" ] || { echo "update-worker.ps1 not found next to $0" >&2; exit 1; }

# winpath turns /c/x or ~/x into C:\x for PowerShell.
winpath() {
	if command -v cygpath >/dev/null 2>&1; then cygpath -w "$1"; else printf '%s\n' "$1"; fi
}

dir=${AJQ_DIR:-}
config=${AJQ_WORKER_CONFIG:-}
logdir=${AJQ_WORKER_LOG_DIR:-}
newexe=""
build=""
release=""
wait=""
force=""
while [ $# -gt 0 ]; do
	case "$1" in
	--dir) dir=${2:?--dir needs a value}; shift 2 ;;
	--config) config=${2:?--config needs a value}; shift 2 ;;
	--log-dir) logdir=${2:?--log-dir needs a value}; shift 2 ;;
	--new-exe) newexe=${2:?--new-exe needs a value}; shift 2 ;;
	--build) build=1; shift ;;
	--release) release=${2:?--release needs a version}; shift 2 ;;
	--wait) wait=${2:?--wait needs a value}; shift 2 ;;
	--force) force=1; shift ;;
	-h | --help) sed -n '2,23p' "$0"; exit 0 ;;
	*) echo "unknown option: $1 (see --help)" >&2; exit 2 ;;
	esac
done
[ -n "$dir" ] || { echo "give the install folder with --dir or AJQ_DIR" >&2; exit 2; }
case "$wait" in *[!0-9]*) echo "--wait must be a number of seconds" >&2; exit 2 ;; esac

set -- -NoProfile -ExecutionPolicy Bypass -File "$(winpath "$ps1")" -Dir "$(winpath "$dir")"
[ -n "$config" ] && set -- "$@" -Config "$(winpath "$config")"
[ -n "$logdir" ] && set -- "$@" -LogDir "$(winpath "$logdir")"
[ -n "$newexe" ] && set -- "$@" -NewExe "$(winpath "$newexe")"
[ -n "$build" ] && set -- "$@" -Build
[ -n "$release" ] && set -- "$@" -Release "$release"
[ -n "$wait" ] && set -- "$@" -WaitSeconds "$wait"
[ -n "$force" ] && set -- "$@" -Force
# The .ps1 reads AJQ_* itself too; clear them so the converted paths win.
unset AJQ_DIR AJQ_WORKER_CONFIG AJQ_WORKER_LOG_DIR
exec powershell.exe "$@"
