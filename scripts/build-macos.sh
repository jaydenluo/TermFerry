#!/bin/bash
# 构建 macOS 发行包：universal 二进制 + ad-hoc 签名 + DMG 安装包
#
# 用法：./scripts/build-macos.sh [输出目录]
#
# 产物：
#   dist/TermFerry.app    双架构应用（Intel + Apple Silicon）
#   dist/TermFerry.dmg    拖拽安装的磁盘映像
#
# 关于签名：
#   本脚本使用 ad-hoc 签名（codesign -s -），无需开发者证书。
#   这足以让应用在本机直接双击打开。
#   但若要分发给其他用户，仍需 Apple Developer 证书做正式签名与公证（notarization），
#   否则对方首次打开时 Gatekeeper 会提示"无法验证开发者"，
#   需右键打开，或到「系统设置 → 隐私与安全性」点「仍要打开」。
#
# 注意：wails build -clean 会清空整个 build/bin 目录，
#       因此各架构分别构建到临时目录，最后再合并。

set -euo pipefail

cd "$(dirname "$0")/.."
ROOT="$(pwd)"
OUT="${1:-$ROOT/dist}"
APP_NAME="TermFerry"
WAILS="${WAILS:-wails}"
STAGE="$ROOT/build/stage"

# Wails 编译绑定时需要有可嵌入的目录，前端随后由 Wails 构建。
if [[ ! -d frontend/dist ]]; then
    mkdir -p frontend/dist
    touch frontend/dist/.gitkeep
fi

rm -rf "$STAGE"
mkdir -p "$STAGE"

echo "==> 构建 arm64"
CGO_ENABLED=1 GOARCH=arm64 GOOS=darwin "$WAILS" build -clean -platform darwin/arm64
mv "$ROOT/build/bin/$APP_NAME.app" "$STAGE/arm64.app"

echo "==> 构建 x86_64"
CGO_ENABLED=1 GOARCH=amd64 GOOS=darwin "$WAILS" build -clean -platform darwin/amd64 -s -skipbindings
mv "$ROOT/build/bin/$APP_NAME.app" "$STAGE/amd64.app"

echo "==> 合并为 universal 二进制"
mkdir -p "$STAGE/universal.app/Contents/MacOS"
lipo -create \
    -output "$STAGE/universal.app/Contents/MacOS/$APP_NAME" \
    "$STAGE/arm64.app/Contents/MacOS/$APP_NAME" \
    "$STAGE/amd64.app/Contents/MacOS/$APP_NAME"

# 复制资源（Info.plist、图标等与架构无关）
cp "$STAGE/arm64.app/Contents/Info.plist" "$STAGE/universal.app/Contents/"
mkdir -p "$STAGE/universal.app/Contents/Resources"
cp -R "$STAGE/arm64.app/Contents/Resources/." "$STAGE/universal.app/Contents/Resources/"

echo "==> ad-hoc 签名（绑定 Info.plist，避免 Gatekeeper 报错）"
codesign --force --deep --sign - "$STAGE/universal.app"
codesign --verify --deep --strict --verbose=2 "$STAGE/universal.app"
lipo -verify_arch arm64 x86_64 "$STAGE/universal.app/Contents/MacOS/$APP_NAME"

echo "==> 复制到 dist"
mkdir -p "$OUT"
rm -rf "$OUT/$APP_NAME.app"
cp -R "$STAGE/universal.app" "$OUT/$APP_NAME.app"

echo "==> 制作 DMG"
DMG_MOUNT=$(mktemp -d)
trap 'rm -rf "$DMG_MOUNT"' EXIT
DMG_STAGE="$DMG_MOUNT/dmg"
mkdir -p "$DMG_STAGE"
cp -R "$OUT/$APP_NAME.app" "$DMG_STAGE/"
ln -s /Applications "$DMG_STAGE/Applications"
cat > "$DMG_STAGE/使用说明.txt" <<'TXT'
TermFerry — SSH 连接与 SFTP 文件传输

安装
  把「TermFerry」拖到「Applications」文件夹即可，无需其他环境配置。

首次打开如果提示「无法验证开发者」
  1. 右键点击应用 → 选择「打开」→ 再点「打开」
  2. 或到「系统设置 → 隐私与安全性」点击「仍要打开」

数据位置（沿用原应用目录）
  ~/Library/Application Support/ServerKeyManager/
    ├─ skmanager.db   台账数据（SQLite 单文件，可直接复制备份）
    └─ keys/          本工具生成的私钥（权限 600）

安全说明
  · 私钥只记录路径，不复制、不外传、不写入数据库
  · 服务器密码默认只用一次即弃，绝不写入磁盘
  · 仅在勾选「记住密码」后存入 macOS 钥匙串
  · 关闭密码登录前必定先通过纯密钥验证，失败自动回滚
TXT
hdiutil create -volname "$APP_NAME" -srcfolder "$DMG_STAGE" \
    -ov -format UDZO "$OUT/$APP_NAME.dmg" > /dev/null

echo "==> 产物"
ls -lh "$OUT"
echo
echo "架构："
lipo -info "$OUT/$APP_NAME.app/Contents/MacOS/$APP_NAME"
echo "签名："
codesign -dv "$OUT/$APP_NAME.app" 2>&1 | grep -E "Identifier=|Signature=" | sed 's/^/  /'
echo "Info.plist 绑定："
codesign -dv "$OUT/$APP_NAME.app" 2>&1 | grep "Info.plist" | sed 's/^/  /' || echo "  (未绑定)"
