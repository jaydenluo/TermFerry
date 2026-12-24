#!/usr/bin/env bash
# Build the optional database executables for one target.
set -euo pipefail
cd "$(dirname "$0")/.."
version="${1:?release version required}"
os="${2:?target OS required}"
arch="${3:?target architecture required}"
output="${4:?output directory required}"
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
case "$os/$arch" in darwin/amd64|darwin/arm64|linux/amd64|linux/arm64|windows/amd64) ;; *) exit 1;; esac
# Check the normal app build before publishing separately compiled drivers.
app_dependencies="$(go list -buildvcs=false -deps .)"
if grep -Eq '^github.com/(duckdb/|ClickHouse/)' <<< "$app_dependencies"; then
  echo 'The base TermFerry build still links an optional database driver' >&2
  exit 1
fi
mkdir -p "$output"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
for engine in duckdb clickhouse; do
  cgo=0
  link_flags='-s -w'
  if [[ "$engine" == duckdb ]]; then
    cgo=1
    if [[ "$os" == windows ]]; then
      # The downloaded executable must run without MinGW runtime DLLs.
      link_flags+=' -linkmode=external -extldflags=-static'
    fi
  fi
  GOOS="$os" GOARCH="$arch" CGO_ENABLED="$cgo" go build -buildvcs=false -trimpath -ldflags="$link_flags" \
    -tags "component_$engine" -o "$work/component" ./cmd/database-component
  if [[ "$(go env GOHOSTOS)" == "$os" && "$(go env GOHOSTARCH)" == "$arch" ]]; then
    cp "$work/component" "$work/component.exe"
    [[ "$("$work/component.exe" --version)" == 1 ]]
  fi
  gzip -n -c "$work/component" > "$output/termferry-$engine-v$version-$os-$arch.gz"
done
