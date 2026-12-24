package filesync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// RsyncEndpoint 包含文件树的实际根目录和经过校验的 SSH 主机公钥。
type RsyncEndpoint struct {
	Root      string
	Host      string
	User      string
	Port      int
	PublicKey ssh.PublicKey
	Conn      *ssh.Client
}

const syncHostAlias = "termferry-sync"

var syncHostPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// NewRsyncTransfer 创建本机 rsync 或源服务器直传的传输函数。
func NewRsyncTransfer(ctx context.Context, source, target RsyncEndpoint, direct bool) (StagedTransfer, func(), error) {
	run, cleanup, err := newRsyncRunner(ctx, source, target, direct)
	if err != nil {
		return nil, cleanup, err
	}
	return func(ctx context.Context, name, temp string, exists bool) error {
		return run(ctx, name, temp, exists, nil, nil)
	}, cleanup, nil
}

type rsyncRunner func(context.Context, string, string, bool, []string, io.Writer) error

func rsyncFileList(names []string) io.Reader {
	if len(names) == 0 {
		return nil
	}
	return strings.NewReader("./" + strings.Join(names, "\x00./") + "\x00")
}
func newRsyncRunner(ctx context.Context, source, target RsyncEndpoint, direct bool) (rsyncRunner, func(), error) {
	cleanup := func() {}
	if direct {
		if source.Conn == nil || target.Conn == nil {
			return nil, cleanup, errors.New("服务器直传需要两个 SSH 端点")
		}
		known, err := knownHostLine(target)
		if err != nil {
			return nil, cleanup, err
		}
		if err := runRemote(ctx, source.Conn, "rsync --version"); err != nil {
			return nil, cleanup, fmt.Errorf("源主机需要可执行的 rsync: %w", err)
		}
		return func(ctx context.Context, name, temp string, exists bool, names []string, progress io.Writer) error {
			left := path.Join(source.Root, name)
			if len(names) > 0 {
				left = path.Dir(left) + "/"
			}
			right := remoteArg(target, path.Dir(path.Join(target.Root, temp))+"/")
			args := rsyncArgs(left, right, path.Dir(path.Join(target.Root, name)), exists, true)
			if len(names) > 0 {
				args = append([]string{"--from0", "--files-from=-"}, args...)
			}
			if progress != nil {
				args = append([]string{"--progress"}, args...)
			}
			rsh, err := remoteShell("TERM_FERRY_KNOWN_HOSTS", target)
			if err != nil {
				return err
			}
			// 已校验的目标公钥仅保存在源端的临时文件，目标认证使用源端现有凭据。
			prefix, suffix, _ := strings.Cut(rsh, "TERM_FERRY_KNOWN_HOSTS")
			quotedRSH := shellQuote(prefix) + "\"$tf_dir/known_hosts\"" + shellQuote(suffix)
			script := "umask 077; tf_dir=$(mktemp -d /tmp/termferry-known.XXXXXXXX) || exit 1; " +
				"trap 'rm -f \"$tf_dir/known_hosts\"; rmdir \"$tf_dir\"' EXIT; " +
				"printf '%s\\n' " + shellQuote(known) + " > \"$tf_dir/known_hosts\" || exit 1; " +
				"rsync " + shellWords(args[:len(args)-3]) + " -e " + quotedRSH + " -- " + shellWords(args[len(args)-2:])
			if err := runRemoteInput(ctx, source.Conn, script, rsyncFileList(names), progress); err != nil {
				return fmt.Errorf("服务器直传失败，请检查两端 rsync 以及源主机到目标主机的 SSH 密钥登录: %w", err)
			}
			return nil
		}, cleanup, nil
	}

	rsync, err := findRsync(ctx)
	if err != nil {
		return nil, cleanup, err
	}
	remote := source
	if target.Conn != nil {
		remote = target
	}
	var rsh string
	if remote.Conn != nil {
		if err := runRemote(ctx, remote.Conn, "rsync --version"); err != nil {
			return nil, cleanup, fmt.Errorf("远程主机需要可执行的 rsync: %w", err)
		}
		relay, identity, closeRelay, err := rsyncRelay(ctx, remote)
		if err != nil {
			return nil, cleanup, err
		}
		remote = relay
		if source.Conn != nil {
			source = relay
		} else {
			target = relay
		}
		cleanup = closeRelay
		known, err := knownHostLine(remote)
		if err != nil {
			cleanup()
			return nil, func() {}, err
		}
		pin, err := os.CreateTemp("", "termferry-known-hosts-*")
		if err != nil {
			cleanup()
			return nil, func() {}, err
		}
		cleanup = func() { _ = os.Remove(pin.Name()); closeRelay() }
		_, writeErr := fmt.Fprintln(pin, known)
		if err := errors.Join(writeErr, pin.Close()); err != nil {
			cleanup()
			return nil, func() {}, err
		}
		rsh, err = remoteShell(filepath.ToSlash(pin.Name()), remote)
		if err == nil {
			rsh = strings.Replace(rsh, "-oIdentitiesOnly=no", "-oIdentitiesOnly=yes", 1) + " -i " + shellQuote(filepath.ToSlash(identity))
		}
		if err != nil {
			cleanup()
			return nil, func() {}, err
		}
	}
	return func(ctx context.Context, name, temp string, exists bool, names []string, progress io.Writer) error {
		left := joinRsyncPath(source, name)
		if len(names) > 0 {
			left = joinRsyncPath(source, path.Dir(name)) + "/"
		}
		right := joinRsyncPath(target, path.Dir(temp)) + "/"
		basis := joinRsyncPath(target, path.Dir(name))
		if source.Conn != nil {
			left = remoteArg(source, left)
		}
		if target.Conn != nil {
			right = remoteArg(target, right)
		}
		args := rsyncArgs(left, right, basis, exists, remote.Conn != nil)
		if len(names) > 0 {
			args = append([]string{"--from0", "--files-from=-"}, args...)
		}
		if rsh != "" {
			args = append(append(append([]string{}, args[:len(args)-3]...), "-e", rsh), args[len(args)-3:]...)
		}
		if progress != nil {
			args = append([]string{"--progress"}, args...)
		}
		cmd := exec.CommandContext(ctx, rsync, args...)
		cmd.Stdin = rsyncFileList(names)
		cmd.WaitDelay = 2 * time.Second
		var output commandOutput
		cmd.Stdout, cmd.Stderr = &output, &output
		if progress != nil {
			cmd.Stdout = progress
		}
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("rsync 差量传输失败: %w%s", err, output.detail())
		}
		return nil
	}, cleanup, nil
}

func findRsync(ctx context.Context) (string, error) {
	candidates := []string{}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, "/opt/homebrew/bin/rsync", "/usr/local/bin/rsync", "/opt/local/bin/rsync")
	}
	if executable, err := exec.LookPath("rsync"); err == nil {
		candidates = append(candidates, executable)
	}
	for _, candidate := range candidates {
		output, err := exec.CommandContext(ctx, candidate, "--version").Output()
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(output)), "rsync  version 3.") {
			return candidate, nil
		}
	}
	return "", errors.New("本机需要可执行的 rsync 3.x，macOS 可使用 Homebrew 安装 rsync")
}

// FindRsync checks the same executable and version used by transfers.
func FindRsync(ctx context.Context) (string, error) { return findRsync(ctx) }

func joinRsyncPath(endpoint RsyncEndpoint, name string) string {
	if endpoint.Conn != nil {
		return path.Join(endpoint.Root, name)
	}
	joined := filepath.ToSlash(filepath.Join(endpoint.Root, filepath.FromSlash(name)))
	if runtime.GOOS == "windows" && len(joined) > 2 && joined[1] == ':' {
		// Windows 版 rsync 通常运行在 Cygwin 环境。
		return "/cygdrive/" + strings.ToLower(joined[:1]) + joined[2:]
	}
	return joined
}

func rsyncArgs(source, target, basis string, exists, remote bool) []string {
	args := []string{"--times", "--perms", "--ignore-times", "--no-whole-file"}
	if remote {
		args = append(args, "-s", "--timeout=30")
	}
	if exists {
		args = append(args, "--copy-dest="+basis)
	}
	return append(args, "--", source, target)
}

func knownHostLine(remote RsyncEndpoint) (string, error) {
	ip, ipErr := netip.ParseAddr(remote.Host)
	if remote.PublicKey == nil || ((ipErr != nil || ip.Zone() != "") && !syncHostPattern.MatchString(remote.Host)) ||
		remote.User == "" || strings.ContainsAny(remote.User, " \t\r\n\x00@/\\") || remote.Port < 1 || remote.Port > 65535 {
		return "", errors.New("rsync 需要有效的主机地址、账号、端口和已校验的主机公钥")
	}
	if _, cert := remote.PublicKey.(*ssh.Certificate); cert {
		return "", errors.New("rsync 传输需要普通 SSH 主机公钥")
	}
	return syncHostAlias + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(remote.PublicKey))), nil
}

func remoteArg(endpoint RsyncEndpoint, file string) string {
	host := endpoint.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return host + ":" + file
}

// remoteShell 使用 rsync 的引号语法配置 SSH，禁用交互和对主机身份的自动信任。
func remoteShell(pin string, endpoint RsyncEndpoint) (string, error) {
	config, devNull := "/dev/null", "/dev/null"
	if runtime.GOOS == "windows" && pin != "TERM_FERRY_KNOWN_HOSTS" {
		config, devNull = "none", "NUL"
	}
	args := []string{"ssh", "-F", config, "-oBatchMode=yes", "-oForwardAgent=no", "-oNumberOfPasswordPrompts=0", "-oIdentitiesOnly=no", "-oStrictHostKeyChecking=yes", "-oCheckHostIP=no",
		"-oGlobalKnownHostsFile=" + devNull, "-oHostKeyAlias=" + syncHostAlias, "-oUserKnownHostsFile=" + pin,
		"-oConnectTimeout=10", "-oServerAliveInterval=10", "-oServerAliveCountMax=2", "-p", strconv.Itoa(endpoint.Port), "-l", endpoint.User}
	for i, arg := range args {
		if strings.ContainsAny(arg, "'\"$%") {
			return "", errors.New("SSH 账号或临时路径包含 rsync 不支持的字符")
		}
		if strings.ContainsRune(arg, ' ') {
			args[i] = "'" + arg + "'"
		}
	}
	return strings.Join(args, " "), nil
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
func shellWords(args []string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		words[i] = shellQuote(arg)
	}
	return strings.Join(words, " ")
}

func runRemote(ctx context.Context, conn *ssh.Client, command string) error {
	return runRemoteInput(ctx, conn, command, nil, nil)
}
func runRemoteInput(ctx context.Context, conn *ssh.Client, command string, input io.Reader, progress io.Writer) error {
	session, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()
	var output commandOutput
	session.Stdin = input
	session.Stdout, session.Stderr = &output, &output
	if progress != nil {
		session.Stdout = progress
	}
	if err := session.Run(command); err != nil {
		return fmt.Errorf("%w%s", err, output.detail())
	}
	return nil
}

// commandOutput bounds retained process output without interrupting the child.
type commandOutput struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *commandOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if remain := 4096 - o.text.Len(); remain > 0 {
		_, _ = o.text.Write(data[:min(remain, len(data))])
	}
	return len(data), nil
}
func (o *commandOutput) detail() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if message := strings.TrimSpace(o.text.String()); message != "" {
		return ": " + message
	}
	return ""
}

// rsync --progress emits one carriage-return-delimited record per update.
// Only single-file transfers use it, so the counter never resets mid-job.
type rsyncProgress struct {
	line            []byte
	limit, credited int64
	report          func(int64)
}

func (p *rsyncProgress) Write(data []byte) (int, error) {
	for _, ch := range data {
		if ch != '\r' && ch != '\n' {
			if len(p.line) < 512 {
				p.line = append(p.line, ch)
			}
			continue
		}
		fields := strings.Fields(string(p.line))
		p.line = p.line[:0]
		if len(fields) < 4 || !strings.HasSuffix(fields[1], "%") || !strings.HasSuffix(fields[2], "/s") {
			continue
		}
		n, err := strconv.ParseInt(strings.ReplaceAll(strings.TrimSuffix(fields[0], "B"), ",", ""), 10, 64)
		if err == nil && n > p.credited && n <= p.limit {
			p.report(n - p.credited)
			p.credited = n
		}
	}
	return len(data), nil
}
