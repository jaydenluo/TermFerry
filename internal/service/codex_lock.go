package service

import (
	"bufio"
	"context"
	"fmt"
	"time"

	"golang.org/x/crypto/ssh"
)

const codexConfigLock = `umask 077
command -v flock >/dev/null 2>&1 || { echo missing-flock; exit 1; }
mkdir -p -- "$1" && cd -- "$1" || { echo config-error; exit 1; }
{
  flock -n 9 || { echo busy; exit 1; }
  legacy=.termferry-install-lock
  if [ -e "$legacy" ]; then
    # Older clients had an eight-minute timeout and left an empty directory on disconnect.
    if [ ! -d "$legacy" ] || [ -L "$legacy" ] ||
      [ -z "$(find "$legacy" -prune -mmin +10 -print)" ] ||
      ! rmdir -- "$legacy"; then
      echo legacy-busy
      exit 1
    fi
  fi
  echo locked
  # Allow the installer watchdog to stop its process group after a transport drop.
  IFS= read -r release || sleep 5
} 9>>.termferry-config.flock
`

// Hold the flock in a dedicated SSH channel, so disconnecting cannot leave a stale lock.
func acquireCodexConfigLock(ctx context.Context, conn *ssh.Client, dir string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	session, err := conn.NewSession()
	if err != nil {
		return nil, err
	}
	acquired := false
	defer func() {
		if !acquired {
			_ = session.Close()
		}
	}()
	input, err := session.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := session.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()
	if err := session.Start("sh -c " + quoteUserCommand(codexConfigLock) + " termferry " + quoteUserCommand(dir)); err != nil {
		return nil, err
	}
	status, _ := bufio.NewReader(output).ReadString('\n')
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch status {
	case "locked\n":
		if !stop() {
			return nil, ctx.Err()
		}
		acquired = true
		return func() {
			timer := time.AfterFunc(3*time.Second, func() { _ = session.Close() })
			defer timer.Stop()
			defer session.Close()
			_, _ = input.Write([]byte("release\n"))
			_ = session.Wait()
		}, nil
	case "busy\n":
		return nil, fmt.Errorf("另一项 Codex 操作正在修改配置，请稍后重试")
	case "legacy-busy\n":
		return nil, fmt.Errorf("检测到旧版 Codex 安装锁，请等待安装结束后重试")
	case "missing-flock\n":
		return nil, fmt.Errorf("服务器缺少 flock，无法锁定 Codex 配置目录")
	default:
		return nil, fmt.Errorf("无法写入 Codex 配置目录 %s，请检查当前账号权限", dir)
	}
}
