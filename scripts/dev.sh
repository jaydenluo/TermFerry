#!/usr/bin/env bash
# 快速开发调试脚本
# 用法:
#   ./scripts/dev.sh           # 默认桌面调试（打开应用窗口）
#   ./scripts/dev.sh desktop   # 桌面调试
#   ./scripts/dev.sh web       # 网页调试（在浏览器中打开 http://localhost:34115）
#   ./scripts/dev.sh -h        # 帮助
#
# 启动前会自动清理占用 34115（wails dev server）和 5173（vite）端口的残留进程。

set -u

MODE="${1:-desktop}"
DEVSERVER_PORT=34115
FRONTEND_PORT=5173
APP_BIN_NAME="TermFerry"

# 定位 wails CLI：优先 PATH，其次 ~/go/bin
if command -v wails >/dev/null 2>&1; then
    WAILS_BIN="wails"
elif [ -x "$HOME/go/bin/wails" ]; then
    WAILS_BIN="$HOME/go/bin/wails"
else
    echo "❌ 未找到 wails CLI，请先执行: go install github.com/wailsapp/wails/v2/cmd/wails@latest" >&2
    exit 1
fi

usage() {
    sed -n '2,10p' "$0"
}

kill_port() {
    local port="$1"
    local pids
    pids="$(lsof -ti ":$port" 2>/dev/null || true)"
    if [ -n "$pids" ]; then
        echo "🧹 端口 $port 被占用 (PID: $(echo "$pids" | tr '\n' ' '))，正在结束..."
        # shellcheck disable=SC2086
        kill $pids 2>/dev/null || true
        sleep 1
        pids="$(lsof -ti ":$port" 2>/dev/null || true)"
        if [ -n "$pids" ]; then
            echo "   普通结束失败，强制结束..."
            # shellcheck disable=SC2086
            kill -9 $pids 2>/dev/null || true
            sleep 0.5
        fi
    fi
}

cleanup() {
    kill_port "$DEVSERVER_PORT"
    kill_port "$FRONTEND_PORT"
    # 清理残留的应用二进制（上次 dev 异常退出时可能遗留）
    local pids
    pids="$(pgrep -x "$APP_BIN_NAME" 2>/dev/null || true)"
    if [ -n "$pids" ]; then
        echo "🧹 发现残留应用进程 (PID: $(echo "$pids" | tr '\n' ' '))，正在结束..."
        # shellcheck disable=SC2086
        kill $pids 2>/dev/null || true
        sleep 0.5
    fi
}

case "$MODE" in
    desktop|d)
        WAILS_ARGS=()
        ;;
    web|browser|b)
        WAILS_ARGS=(-browser)
        ;;
    -h|--help|help)
        usage
        exit 0
        ;;
    *)
        echo "❌ 未知模式: $MODE (可选: desktop / web)"
        usage
        exit 1
        ;;
esac

cleanup

echo "🚀 启动 wails dev ($MODE 模式)..."
if [ "$MODE" = "web" ] || [ "$MODE" = "browser" ] || [ "$MODE" = "b" ]; then
    echo "   浏览器调试地址: http://localhost:$DEVSERVER_PORT"
fi

# bash 3.2（macOS 自带）在 set -u 下展开空数组会报 "unbound variable"，
# 因此用 ${arr[@]+"${arr[@]}"} 的写法兼容空数组。
# 默认 INFO 级别，过滤 DEB/TRA 噪音，只显示真正的警告和错误；
# 需要看完整调试日志时: DEV_VERBOSE=1 ./scripts/dev.sh
if [ "${DEV_VERBOSE:-0}" = "1" ]; then
    exec "$WAILS_BIN" dev ${WAILS_ARGS[@]+"${WAILS_ARGS[@]}"}
else
    exec "$WAILS_BIN" dev -loglevel Info ${WAILS_ARGS[@]+"${WAILS_ARGS[@]}"}
fi
