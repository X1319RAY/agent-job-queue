#!/bin/sh
# Build the release binaries into dist/release/<version>/ with a SHA256SUMS file.
# Usage: scripts/build-release.sh [version]
#   version defaults to `git describe --tags --always --dirty` (e.g. dceb9c1).
#   For a GitHub release, tag first and give the tag: scripts/build-release.sh v0.1.0
# Then:  gh release create <version> dist/release/<version>/* --title <version> --notes "..."
# To update a Windows worker from the result: scripts/update-worker.sh --release <version>
set -eu
cd "$(dirname "$0")/.."
v=${1:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
echo "version $v"
out=dist/release/$v
rm -rf "$out"
mkdir -p "$out"
for target in linux/amd64 linux/arm64 windows/amd64 darwin/arm64; do
	os=${target%/*}
	arch=${target#*/}
	ext=
	[ "$os" = windows ] && ext=.exe
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$v" \
		-o "$out/ajq_${v}_${os}_${arch}$ext" ./cmd/ajq
done
(cd "$out" && sha256sum ajq_* > SHA256SUMS)
ls -l "$out"
