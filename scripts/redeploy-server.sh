#!/bin/sh
# Build ajq from this checkout, replace the binary the server's systemd user
# service runs, restart it, and check /healthz.
# Usage: scripts/redeploy-server.sh
#
# Nothing about your machine is built in. The binary path and listen address
# are read from the unit itself (ExecStart and AJQ_LISTEN, drop-ins included);
# the unit names come from these environment variables:
#   AJQ_SERVER_UNIT  server unit (default ajq-server.service)
#   AJQ_WORKER_UNIT  a worker on this machine that runs the same binary
#                    (default ajq-worker.service; skipped if it is not running)
#   AJQ_WORKER_WAIT  seconds to wait for that worker's running job (default 1800)
#
# The previous binary is kept as <binary>.old; if the new one fails its health
# check, it is put back and the service restarted again.
# Running jobs are not lost: their state is in SQLite, and workers retry while
# the server is down for the few seconds of the restart. The worker is
# restarted only once it has no job running. Windows workers are updated on
# their own machine with scripts/update-worker.ps1 (or update-worker.sh).
set -eu

unit=${AJQ_SERVER_UNIT:-ajq-server.service}
cd "$(dirname "$0")/.."

bin=$(systemctl --user show -p ExecStart --value "$unit" | sed -n 's/^{ path=\([^ ;]*\).*/\1/p')
[ -n "$bin" ] || { echo "cannot read ExecStart of $unit" >&2; exit 1; }
listen=$(systemctl --user show -p Environment --value "$unit" | tr ' ' '\n' | sed -n 's/^AJQ_LISTEN=//p')
listen=${listen:-127.0.0.1:8080}
version=$(git describe --always --dirty 2>/dev/null || echo dev)

echo "build $version -> $bin"
tmp="$bin.new"
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$tmp" ./cmd/ajq

[ -f "$bin" ] && cp -p "$bin" "$bin.old"
mv -f "$tmp" "$bin"

healthy() {
	i=0
	while [ $i -lt 20 ]; do
		curl -fsS "http://$listen/healthz" >/dev/null 2>&1 && return 0
		sleep 0.5
		i=$((i + 1))
	done
	return 1
}

# restart_worker restarts the Linux worker unit, if installed and running,
# after waiting for it to finish the job it is running: stopping it mid-run
# would kill the agent CLI and cost the job an attempt.
restart_worker() {
	w=${AJQ_WORKER_UNIT:-ajq-worker.service}
	systemctl --user is-active --quiet "$w" || return 0
	waited=0
	while :; do
		pid=$(systemctl --user show -p MainPID --value "$w")
		[ "$pid" -gt 0 ] && pgrep -P "$pid" >/dev/null || break
		if [ "$waited" -ge "${AJQ_WORKER_WAIT:-1800}" ]; then
			echo "warning: $w is still running a job after ${waited}s; not restarted (run: systemctl --user restart $w)" >&2
			return 0
		fi
		[ "$waited" -eq 0 ] && echo "waiting for $w to finish its current job..."
		sleep 10
		waited=$((waited + 10))
	done
	systemctl --user restart "$w"
	echo "ok: $w restarted"
}

systemctl --user restart "$unit"
if healthy; then
	echo "ok: $unit is running $("$bin" version) on http://$listen/"
	restart_worker
	exit 0
fi

echo "health check failed; recent log:" >&2
journalctl --user -u "$unit" -n 20 --no-pager >&2 || true
if [ -f "$bin.old" ]; then
	echo "restoring the previous binary" >&2
	mv -f "$bin.old" "$bin"
	systemctl --user restart "$unit"
	healthy && echo "rolled back: $unit is running $("$bin" version)" >&2
fi
exit 1
