package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type databaseBackupTarget struct {
	restoreKey [32]byte
	workspace  *workspace
	profile    DatabaseProfile
	password   string
	lifetime   context.Context
}

func (s *Service) databaseBackupTarget(workspaceID, profileID string) (databaseBackupTarget, error) {
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return databaseBackupTarget{}, err
	}
	ws.database.mu.Lock()
	defer ws.database.mu.Unlock()
	session := ws.database.sessions[profileID]
	if session == nil || session.ctx.Err() != nil {
		return databaseBackupTarget{}, fmt.Errorf("数据库尚未连接")
	}
	return databaseBackupTarget{
		workspace: ws, profile: session.profile, password: session.password,
		lifetime: session.ctx, restoreKey: session.restoreKey,
	}, nil
}

func (s *Service) databaseNativeListener(ctx context.Context, workspaceID string, target databaseBackupTarget) (int, func(), error) {
	lookupCtx, finish := databaseRequestContext(ctx, target.lifetime)
	defer finish()
	network, address, err := s.databaseAddress(lookupCtx, workspaceID, target.workspace, target.profile)
	if err != nil {
		return 0, nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, nil, err
	}
	relayCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(relayCtx, func() { _ = listener.Close() })
	var workers sync.WaitGroup
	workers.Add(1) // The accept loop counts as a worker while it can add relays.
	go func() {
		defer workers.Done()
		for {
			local, err := listener.Accept()
			if err != nil {
				return
			}
			workers.Go(func() {
				relayDatabaseNativeConnection(relayCtx, target.workspace, local, network, address)
			})
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, func() {
		cancel()
		_ = listener.Close()
		workers.Wait()
		stop()
	}, nil
}

func relayDatabaseNativeConnection(ctx context.Context, workspace *workspace, local net.Conn, network, address string) {
	defer local.Close()
	dialCtx, cancel := context.WithTimeout(ctx, databaseConnectTimeout)
	remote, err := workspace.dialDatabase(dialCtx, network, address)
	cancel()
	if err != nil {
		return
	}
	defer remote.Close()
	stop := context.AfterFunc(ctx, func() {
		_ = local.Close()
		_ = remote.Close()
	})
	defer stop()
	var relay sync.WaitGroup
	relay.Go(func() {
		_, _ = io.Copy(remote, local)
		if half, ok := remote.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
	})
	_, _ = io.Copy(local, remote)
	_ = local.Close()
	_ = remote.Close()
	relay.Wait()
}

type databaseNativeTool struct {
	path    string
	version string
	major   int
	env     []string
}

var (
	postgresToolVersion = regexp.MustCompile(`^pg_(?:dump|restore) \(PostgreSQL\) (\d+)(?:\.|\s|$)`)
	mysqlToolVersion    = regexp.MustCompile(`^(?:mysql|mysqldump)\s+Ver\s+(\d+)(?:\.\S+)?\s`)
	databaseServerMajor = regexp.MustCompile(`^(?:PostgreSQL )?(\d+)\.`)
)

func nativeDatabaseEnv() []string {
	env := make([]string, 0)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "PG") || strings.HasPrefix(key, "MYSQL_") || key == "LIBMYSQL_ENABLE_CLEARTEXT_PLUGIN" {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "LC_ALL=C")
}

func resolveDatabaseNativeTool(ctx context.Context, engine, tool, path string) (databaseNativeTool, error) {
	env := nativeDatabaseEnv()
	if path != "" && !filepath.IsAbs(path) {
		return databaseNativeTool{}, fmt.Errorf("请选择 %s 的本机绝对路径", tool)
	}
	if path == "" {
		var err error
		path, err = exec.LookPath(tool)
		if err != nil && runtime.GOOS == "darwin" {
			for _, root := range []string{"/opt/homebrew/opt", "/usr/local/opt"} {
				for _, formula := range []string{"postgresql@18", "postgresql@17", "postgresql@16", "libpq", "mysql@8.0", "mysql@8.4", "mysql"} {
					candidate := filepath.Join(root, formula, "bin", tool)
					if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
						path = candidate
						break
					}
				}
				if path != "" {
					break
				}
			}
		}
		if path == "" {
			return databaseNativeTool{}, fmt.Errorf("找不到本机 %s，请选择兼容版本的工具", tool)
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, path, "--version")
	cmd.Env = env
	var output dockerOutputBuffer
	output.limit = 2048
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return databaseNativeTool{}, fmt.Errorf("无法读取本机 %s 的版本", tool)
	}
	version := strings.TrimSpace(string(output.data))
	if engine == DatabaseMySQL && strings.HasPrefix(version, path+" ") {
		version = strings.TrimPrefix(version, path+" ")
		version = tool + " " + strings.TrimSpace(version)
	}
	if output.truncated || strings.Contains(version, "\n") || !strings.HasPrefix(version, tool+" ") {
		return databaseNativeTool{}, fmt.Errorf("工具路径未返回 %s 的版本", tool)
	}
	pattern := postgresToolVersion
	if engine == DatabaseMySQL {
		pattern = mysqlToolVersion
	}
	match := pattern.FindStringSubmatch(version)
	if len(match) != 2 {
		return databaseNativeTool{}, fmt.Errorf("无法识别 %s 版本", tool)
	}
	major, _ := strconv.Atoi(match[1])
	return databaseNativeTool{path, version, major, env}, nil
}

func validateBackupToolVersion(engine, serverVersion string, tool databaseNativeTool) error {
	match := databaseServerMajor.FindStringSubmatch(serverVersion)
	if len(match) != 2 {
		return fmt.Errorf("无法识别数据库版本")
	}
	major, _ := strconv.Atoi(match[1])
	if engine == DatabasePostgres && tool.major >= major || engine == DatabaseMySQL && tool.major == major && major >= 8 {
		return nil
	}
	return fmt.Errorf("本机工具版本与数据库版本不兼容")
}

func mysqlNativeOption(value string) (string, error) {
	if strings.ContainsRune(value, 0) {
		return "", fmt.Errorf("数据库用户名或密码包含无法传递给本机工具的字符")
	}
	escaped := strings.NewReplacer("\\", "\\\\", "\n", "\\n", "\r", "\\r", "\t", "\\t", "\"", "\\\"").Replace(value)
	return "\"" + escaped + "\"", nil
}

func databaseNativeCredentials(profile DatabaseProfile, password string, port int, tool databaseNativeTool) ([]string, []string, func(), error) {
	dir, err := makeDatabaseBackupDirectory("", "termferry-db-tool-")
	if err != nil {
		return nil, nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	args, env, err := writeNativeDatabaseCredentials(dir, profile, password, port, tool.env)
	if err != nil {
		cleanup()
		return nil, nil, nil, err
	}
	return args, env, cleanup, nil
}

func writeNativeDatabaseCredentials(dir string, profile DatabaseProfile, password string, port int, env []string) ([]string, []string, error) {
	env = append([]string{}, env...)
	rootPath := ""
	if profile.TLSRootCA != "" {
		rootPath = filepath.Join(dir, "ca.pem")
		if err := os.WriteFile(rootPath, []byte(profile.TLSRootCA), 0o600); err != nil {
			return nil, nil, err
		}
	}
	if profile.Engine == DatabasePostgres {
		if strings.ContainsAny(profile.Username+profile.Database+password, "\r\n\x00") {
			return nil, nil, fmt.Errorf("数据库用户名、数据库名称或密码包含无法传递给本机工具的字符")
		}
		passEscape := strings.NewReplacer("\\", "\\\\", ":", "\\:")
		passFile := filepath.Join(dir, "pgpass")
		fields := []string{"*", strconv.Itoa(port), passEscape.Replace(profile.Database), passEscape.Replace(profile.Username), passEscape.Replace(password)}
		if err := os.WriteFile(passFile, []byte(strings.Join(fields, ":")+"\n"), 0o600); err != nil {
			return nil, nil, err
		}
		host, mode := "127.0.0.1", "disable"
		if profile.TLSMode == "verify-full" {
			host, mode = profile.TLSServerName, "verify-full"
			if rootPath == "" {
				rootPath = "system"
			}
		}
		if profile.TLSMode == "require" {
			mode = "require"
			// libpq's require mode verifies a default root when it exists.
			// An explicitly absent file preserves the selected encryption mode.
			rootPath = filepath.Join(dir, "no-root-ca")
		}
		env = append(env, "PGHOST="+host, "PGHOSTADDR=127.0.0.1", "PGPORT="+strconv.Itoa(port),
			"PGUSER="+profile.Username, "PGDATABASE="+profile.Database, "PGPASSFILE="+passFile,
			"PGSSLMODE="+mode, "PGSSLCERT="+filepath.Join(dir, "no-client-cert"), "PGCONNECT_TIMEOUT=10",
			"PGGSSENCMODE=disable")
		if rootPath != "" {
			env = append(env, "PGSSLROOTCERT="+rootPath)
		}
		return nil, env, nil
	}
	mode, host := "DISABLED", "127.0.0.1"
	if profile.TLSMode == "require" {
		mode = "REQUIRED"
	}
	if profile.TLSMode == "verify-full" {
		switch profile.TLSServerName {
		case "localhost":
			// TCP is explicit. Refuse a non-loopback localhost resolution.
			addresses, err := net.LookupIP("localhost")
			if err != nil || len(addresses) == 0 {
				return nil, nil, fmt.Errorf("无法确认 localhost 的回环地址")
			}
			for _, address := range addresses {
				if !address.IsLoopback() {
					return nil, nil, fmt.Errorf("localhost 必须解析为回环地址")
				}
			}
			host = "localhost"
		case "127.0.0.1":
		default:
			return nil, nil, fmt.Errorf("此 MySQL 原生工具只能在 SSH 临时回环通道上校验 localhost 或 127.0.0.1 证书")
		}
		if rootPath == "" {
			return nil, nil, fmt.Errorf("MySQL 本机工具需要连接配置中的 PEM 根证书来验证证书身份")
		}
		mode = "VERIFY_IDENTITY"
	}
	user, err := mysqlNativeOption(profile.Username)
	if err != nil {
		return nil, nil, err
	}
	secret, err := mysqlNativeOption(password)
	if err != nil {
		return nil, nil, err
	}
	configPath := filepath.Join(dir, "mysql.cnf")
	data := "[client]\nuser=" + user + "\npassword=" + secret + "\n"
	if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
		return nil, nil, err
	}
	args := []string{"--defaults-file=" + configPath, "--protocol=TCP", "--host=" + host, "--port=" + strconv.Itoa(port), "--ssl-mode=" + mode}
	if rootPath != "" {
		args = append(args, "--ssl-ca="+rootPath)
	}
	env = append(env, "MYSQL_TEST_LOGIN_FILE="+filepath.Join(dir, "no-login-file"))
	return args, env, nil
}

func (s *Service) runDatabaseNativeTool(ctx context.Context, workspaceID string, target databaseBackupTarget, tool databaseNativeTool, args []string, stdin io.Reader, stdout io.Writer) error {
	port, closeListener, err := s.databaseNativeListener(ctx, workspaceID, target)
	if err != nil {
		return err
	}
	defer closeListener()
	prefix, env, clean, err := databaseNativeCredentials(target.profile, target.password, port, tool)
	if err != nil {
		return err
	}
	defer clean()
	cmd := exec.CommandContext(ctx, tool.path, append(prefix, args...)...)
	cmd.Env, cmd.Stdin, cmd.Stdout = env, stdin, stdout
	var stderr dockerOutputBuffer
	stderr.limit = 8192
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		message := strings.TrimSpace(strings.ToValidUTF8(string(stderr.data), "�"))
		if target.password != "" {
			message = strings.ReplaceAll(message, target.password, "[redacted]")
		}
		if errors.Is(err, context.Canceled) || message == "" {
			return err
		}
		return fmt.Errorf("%w (%s)", err, message)
	}
	return nil
}
