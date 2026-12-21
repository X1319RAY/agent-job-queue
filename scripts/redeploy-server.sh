#!/bin/sh
# Build ajq from this checkout, replace the binary the systemd user service
# runs, restart the service, and check /healthz.
# Usage: scripts/redeploy-server.sh
#
# The binary path and listen address are read from ajq-server.service itself
# (ExecStart and AJQ_LISTEN), so overrides in ajq-server.service.d/ are honoured.
# The previous binary is kept as <binary>.old; if the new one fails its health
# check, it is put back and the service restarted again.
# Running jobs are not lost: their state is in SQLite, and workers retry while
# the server is down for the few seconds of the restart.
set -eu

unit=ajq-server.service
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

systemctl --user restart "$unit"
if healthy; then
	echo "ok: $unit is running $("$bin" version) on http://$listen/"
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
