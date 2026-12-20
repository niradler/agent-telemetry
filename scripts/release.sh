#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<USAGE
Build agent-telemetry release binaries on a macOS arm64 host with Docker.

Usage: scripts/release.sh --version vX.Y.Z [--out DIR] [--targets LIST]

  --version   version stamped into the binaries (required)
  --out       output directory (default: dist)
  --targets   comma-separated subset of darwin-arm64,darwin-amd64,linux-arm64,linux-amd64,windows-amd64 (default: all)

Writes agent-telemetry-<os>-<arch>[.exe] and SHA256SUMS into the output directory.
USAGE
}

version="" out="dist" targets="darwin-arm64,darwin-amd64,linux-arm64,linux-amd64,windows-amd64"
while [ $# -gt 0 ]; do
  case "$1" in
    --version) version="${2:?}"; shift 2 ;;
    --out) out="${2:?}"; shift 2 ;;
    --targets) targets="${2:?}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown flag: $1" >&2; usage >&2; exit 2 ;;
  esac
done
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || { echo "--version must look like v1.2.3" >&2; exit 2; }
[ "$(uname -s)-$(uname -m)" = "Darwin-arm64" ] || { echo "run on macOS arm64" >&2; exit 2; }
command -v docker >/dev/null || { echo "docker is required" >&2; exit 2; }

cd "$(dirname "$0")/.."
mkdir -p "$out"
out="$(cd "$out" && pwd)"
go_image="golang:$(go mod edit -json | sed -n 's/.*"Go": "\(.*\)".*/\1/p')"
ldflags="-s -w -X main.version=$version"

build_darwin() {
  local arch=$1 cc=clang
  [ "$arch" = amd64 ] && cc="clang -arch x86_64"
  CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" CC="$cc" CXX="${cc/clang/clang++}" \
    go build -trimpath -ldflags="$ldflags" -o "$out/agent-telemetry-darwin-$arch" ./cmd/agent-telemetry
}

build_linux() {
  local arch=$1
  docker run --rm --platform "linux/$arch" -v "$PWD":/src -v "$out":/out -v "agent-telemetry-gomod-$arch":/go/pkg/mod -w /src \
    -e CGO_ENABLED=1 "$go_image-bookworm" \
    go build -buildvcs=false -trimpath -ldflags="$ldflags" -o "/out/agent-telemetry-linux-$arch" ./cmd/agent-telemetry
}

build_windows() {
  docker run --rm --platform linux/arm64 -v "$PWD":/src -v "$out":/out -v agent-telemetry-gomod-arm64:/go/pkg/mod -w /src -e DEBIAN_FRONTEND=noninteractive \
    "$go_image-trixie" bash -euc '
      apt-get update -qq >/dev/null
      apt-get install -y -qq g++-mingw-w64-ucrt64 >/dev/null
      for a in /usr/lib/gcc/x86_64-w64-mingw32ucrt/*/*.a; do x86_64-w64-mingw32ucrt-ranlib "$a"; done
      CGO_ENABLED=1 GOOS=windows GOARCH=amd64 CC=x86_64-w64-mingw32ucrt-gcc CXX=x86_64-w64-mingw32ucrt-g++ \
        go build -buildvcs=false -trimpath -ldflags="$1" -o /out/agent-telemetry-windows-amd64.exe ./cmd/agent-telemetry
    ' _ "$ldflags"
}

IFS=, read -ra list <<<"$targets"
for target in "${list[@]}"; do
  echo "building $target"
  case "$target" in
    darwin-arm64|darwin-amd64) build_darwin "${target#darwin-}" ;;
    linux-arm64|linux-amd64) build_linux "${target#linux-}" ;;
    windows-amd64) build_windows ;;
    *) echo "unknown target: $target" >&2; exit 2 ;;
  esac
done

(cd "$out" && shasum -a 256 agent-telemetry-* > SHA256SUMS && cat SHA256SUMS)
