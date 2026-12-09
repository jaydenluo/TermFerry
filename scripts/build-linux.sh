#!/usr/bin/env bash
# Build native .deb and .rpm packages with Wails and WebKitGTK 4.1.
set -euo pipefail

cd "$(dirname "$0")/.."
output="$(realpath -m "${1:-dist/linux}")"
version="$(jq -er '.info.productVersion' wails.json)"
if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "Invalid release version: $version" >&2
    exit 1
fi

case "$(uname -m)" in
    x86_64) deb_arch=amd64; rpm_arch=x86_64 ;;
    aarch64) deb_arch=arm64; rpm_arch=aarch64 ;;
    *) echo "Unsupported Linux architecture: $(uname -m)" >&2; exit 1 ;;
esac

pkg-config --exists gtk+-3.0 webkit2gtk-4.1
desktop-file-validate build/linux/termferry.desktop

# Wails generates Go bindings before building the frontend.
if [[ ! -d frontend/dist ]]; then
    mkdir -p frontend/dist
    touch frontend/dist/.gitkeep
fi
CGO_ENABLED=1 "${WAILS:-wails}" build -clean -platform "linux/$deb_arch" -tags webkit2_41 -trimpath

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
payload="$work/deb"
mkdir -p "$payload/DEBIAN" "$output"

install -Dm755 build/bin/TermFerry "$payload/usr/bin/termferry"
install -Dm644 build/linux/termferry.desktop "$payload/usr/share/applications/termferry.desktop"
install -Dm644 build/appicon.svg "$payload/usr/share/icons/hicolor/scalable/apps/termferry.svg"

cat > "$payload/DEBIAN/control" <<CONTROL
Package: termferry
Version: $version
Architecture: $deb_arch
Section: net
Priority: optional
Maintainer: TermFerry <7451947+jaydenluo@users.noreply.github.com>
Depends: libc6 (>= 2.35), libgtk-3-0, libglib2.0-0, libwebkit2gtk-4.1-0, xdg-utils
Description: Desktop SSH terminal and SFTP client
 TermFerry combines interactive SSH sessions, SFTP file management, and
 reusable folder synchronization tasks in a desktop application.
CONTROL
dpkg-deb --root-owner-group --build "$payload" "$output/TermFerry-v$version-linux-$deb_arch.deb"

rpmbuild -bb --target "$rpm_arch" \
    --define "_topdir $work/rpm" \
    --define "termferry_version $version" \
    --define "termferry_payload $payload" \
    build/linux/termferry.spec
install -m644 "$work/rpm/RPMS/$rpm_arch/termferry-$version-1.$rpm_arch.rpm" \
    "$output/TermFerry-v$version-linux-$rpm_arch.rpm"
