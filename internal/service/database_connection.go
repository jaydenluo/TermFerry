package service

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	mysql "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"golang.org/x/crypto/ssh"
)

const databaseConnectTimeout = 10 * time.Second
const directDatabaseWorkspaceID = "database-direct"

func (s *Service) getDatabaseWorkspace(workspaceID string) (*workspace, error) {
	if workspaceID == directDatabaseWorkspaceID {
		return &s.directDatabaseWorkspace, nil
	}
	return s.getSSHConnection(workspaceID)
}

func validateDatabaseTransportScope(serverID, transport string) error {
	if transport == "local" {
		return nil
	}
	if (serverID == "") != (transport == "direct") {
		return fmt.Errorf("数据库连接方式与所选服务器不匹配")
	}
	return nil
}

func (w *workspace) dialDatabase(ctx context.Context, network, address string) (net.Conn, error) {
	if w.serverID == "" && w.conn == nil {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	return w.conn.DialContext(ctx, network, address)
}

type DatabaseConnectionInfo struct {
	ProfileID   string `json:"profileId"`
	Engine      string `json:"engine"`
	Version     string `json:"version"`
	Database    string `json:"database"`
	HasPassword bool   `json:"hasPassword"`
}

type databaseWorkspace struct {
	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	sessions map[string]*databaseSession
	pending  map[string]*databaseOpen
	closed   bool
}

type databaseOpen struct {
	cancel context.CancelFunc
}

type databaseSession struct {
	mcpID          string // Desktop selection nonce, scoped to this connection lifetime.
	releaseArchive func()
	restoreKey     [32]byte
	profile        DatabaseProfile
	password       string
	ctx            context.Context
	cancel         context.CancelFunc
	pools          map[string]*sql.DB
	transactions   map[string]*databaseManualTransaction
}

func (w *workspace) databaseContext() (context.Context, error) {
	w.database.mu.Lock()
	defer w.database.mu.Unlock()
	db := &w.database
	if db.closed {
		return nil, errDatabaseWorkspaceClosed
	}
	if db.ctx == nil {
		db.ctx, db.cancel = context.WithCancel(context.Background())
		db.sessions = make(map[string]*databaseSession)
		db.pending = make(map[string]*databaseOpen)
		if w.conn != nil {
			go func() {
				_ = w.conn.Wait()
				w.closeDatabases()
			}()
		}
	}
	return db.ctx, nil
}

var errDatabaseWorkspaceClosed = errors.New("SSH 工作台已断开，请重新连接")

func (w *workspace) closeDatabases() {
	w.database.mu.Lock()
	db := &w.database
	db.closed = true
	if db.cancel != nil {
		db.cancel()
	}
	sessions := db.sessions
	db.sessions = nil
	db.pending = nil
	w.database.mu.Unlock()
	for _, session := range sessions {
		session.close()
	}
}

func (session *databaseSession) close() {
	session.cancel()
	for _, pool := range session.pools {
		_ = pool.Close()
	}
	if session.releaseArchive != nil {
		session.releaseArchive()
	}
}

func (s *Service) closeDatabaseProfileSessions(serverID, profileID string) {
	s.wsMu.Lock()
	var workspaces []*workspace
	if serverID == "" {
		workspaces = append(workspaces, &s.directDatabaseWorkspace)
	}
	for _, ws := range s.workspaces {
		if ws.serverID == serverID {
			workspaces = append(workspaces, ws)
		}
	}
	s.wsMu.Unlock()
	for _, ws := range workspaces {
		ws.closeDatabase(profileID)
	}
}

func (w *workspace) closeDatabase(profileID string) {
	w.database.mu.Lock()
	if operation := w.database.pending[profileID]; operation != nil {
		operation.cancel()
		delete(w.database.pending, profileID)
	}
	session := w.database.sessions[profileID]
	delete(w.database.sessions, profileID)
	w.database.mu.Unlock()
	if session != nil {
		session.close()
	}
}

func databaseRequestContext(ctx, workspaceCtx context.Context) (context.Context, context.CancelFunc) {
	return databaseOperationContext(ctx, workspaceCtx, databaseConnectTimeout)
}

func databaseOperationContext(ctx, workspaceCtx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	next, cancel := context.WithTimeout(ctx, timeout)
	stop := context.AfterFunc(workspaceCtx, cancel)
	if workspaceCtx.Err() != nil {
		cancel()
	}
	return next, func() {
		stop()
		cancel()
	}
}

func (s *Service) TestDatabaseConnection(ctx context.Context, workspaceID string, input DatabaseConnectionInput) (DatabaseConnectionInfo, error) {
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return DatabaseConnectionInfo{}, err
	}
	workspaceCtx, err := ws.databaseContext()
	if err != nil {
		return DatabaseConnectionInfo{}, err
	}
	ctx, cancel := databaseOperationContext(ctx, workspaceCtx, databaseOpeningTimeout(input.Profile.Engine))
	defer cancel()
	profile, err := normalizeDatabaseProfile(input.Profile)
	if err != nil {
		return DatabaseConnectionInfo{}, err
	}
	profile.ServerID = ws.serverID
	if err := validateDatabaseTransportScope(ws.serverID, profile.Transport); err != nil {
		return DatabaseConnectionInfo{}, err
	}
	if profile.ID != "" && input.Password == "" {
		s.databaseProfileMu.Lock()
		saved, readErr := s.databaseProfile(ws.serverID, profile.ID)
		if readErr == nil && sameDatabaseCredentialTarget(saved, profile) {
			profile.HasPassword = saved.HasPassword
		}
		if input.RememberPassword && !profile.HasPassword {
			s.databaseProfileMu.Unlock()
			return DatabaseConnectionInfo{}, fmt.Errorf("当前连接设置无法复用已保存的密码，请重新输入数据库密码后测试")
		}
		input.Password, err = s.databasePassword(ctx, profile, input.Password)
		s.databaseProfileMu.Unlock()
		if err != nil {
			return DatabaseConnectionInfo{}, err
		}
	}
	pool, err := s.newDatabasePool(ctx, workspaceID, ws, profile, input.Password)
	if err != nil {
		return DatabaseConnectionInfo{}, err
	}
	defer pool.Close()
	probeCtx, stopProbe := context.WithTimeout(ctx, databaseConnectTimeout)
	defer stopProbe()
	return queryDatabaseConnectionInfo(probeCtx, pool, profile)
}

func (s *Service) OpenDatabaseConnection(ctx context.Context, workspaceID, profileID, password string) (DatabaseConnectionInfo, error) {
	return s.openDatabaseConnection(ctx, workspaceID, profileID, password, false, nil)
}

func (s *Service) OpenDatabaseConnectionAndRemember(ctx context.Context, workspaceID, profileID, password string) (DatabaseConnectionInfo, error) {
	return s.openDatabaseConnection(ctx, workspaceID, profileID, password, password != "", nil)
}

func (s *Service) openDatabaseConnection(ctx context.Context, workspaceID, profileID, password string, remember bool, scheduled *databaseBackupPresetRecord) (DatabaseConnectionInfo, error) {
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return DatabaseConnectionInfo{}, err
	}
	workspaceCtx, err := ws.databaseContext()
	if err != nil {
		return DatabaseConnectionInfo{}, err
	}
	ctx, finish := databaseOperationContext(ctx, workspaceCtx, 5*time.Minute)
	defer finish()
	s.databaseProfileMu.Lock()
	profile, err := s.databaseProfile(ws.serverID, profileID)
	if err == nil {
		err = validateDatabaseTransportScope(ws.serverID, profile.Transport)
	}
	if err == nil && scheduled != nil {
		if databaseBackupProfileSignature(profile) != scheduled.Signature {
			err = errors.New("数据库连接配置已变化，请重新保存备份配置")
		} else if scheduled.NeedsPassword && !profile.HasPassword {
			err = errors.New("缺少数据库密码，请连接数据库并保存密码")
		}
	}
	if err == nil {
		password, err = s.databasePassword(ctx, profile, password)
	}
	if err != nil {
		s.databaseProfileMu.Unlock()
		return DatabaseConnectionInfo{}, err
	}
	ws.database.mu.Lock()
	if ws.database.closed || ctx.Err() != nil {
		ws.database.mu.Unlock()
		s.databaseProfileMu.Unlock()
		return DatabaseConnectionInfo{}, errDatabaseWorkspaceClosed
	}
	if ws.database.pending[profileID] != nil {
		ws.database.mu.Unlock()
		s.databaseProfileMu.Unlock()
		return DatabaseConnectionInfo{}, fmt.Errorf("正在连接此数据库")
	}
	operationCtx, cancelOperation := context.WithTimeout(ctx, databaseOpeningTimeout(profile.Engine))
	operation := &databaseOpen{cancel: cancelOperation}
	ws.database.pending[profileID] = operation
	ws.database.mu.Unlock()
	s.databaseProfileMu.Unlock()
	defer func() {
		ws.database.mu.Lock()
		// A close can remove this operation and permit a new connection.
		if ws.database.pending[profileID] == operation {
			delete(ws.database.pending, profileID)
		}
		ws.database.mu.Unlock()
		cancelOperation()
	}()

	// A local SQLite package can also be opened directly in the database
	// workspace. Keep the archive busy until all session pools are closed.
	var releaseArchive func()
	if profile.Engine == DatabaseSQLite {
		if resolved, e := filepath.EvalSymlinks(profile.LocalPath); e == nil && strings.EqualFold(filepath.Ext(filepath.Dir(resolved)), ".tfbackup") {
			releaseArchive, err = lockDatabaseBackupPath(filepath.Dir(resolved))
			if err != nil {
				return DatabaseConnectionInfo{}, err
			}
		}
	}
	sessionCtx, cancelSession := context.WithCancel(workspaceCtx)
	pool, err := s.newDatabasePoolWithContext(operationCtx, sessionCtx, workspaceID, ws, profile, password)
	if err != nil {
		cancelSession()
		if releaseArchive != nil {
			releaseArchive()
		}
		return DatabaseConnectionInfo{}, err
	}
	session := &databaseSession{
		releaseArchive: releaseArchive,
		profile:        profile, password: password, ctx: sessionCtx, cancel: cancelSession,
		pools: map[string]*sql.DB{profile.Database: pool},
	}
	rand.Read(session.restoreKey[:])
	probeCtx, stopProbe := context.WithTimeout(operationCtx, databaseConnectTimeout)
	defer stopProbe()
	info, err := queryDatabaseConnectionInfo(probeCtx, pool, profile)
	if remember && err == nil && profile.Transport != "local" {
		s.databaseProfileMu.Lock()
		defer s.databaseProfileMu.Unlock()
	}
	ws.database.mu.Lock()
	if err != nil || operationCtx.Err() != nil || ws.database.closed {
		ws.database.mu.Unlock()
		session.close()
		if err == nil {
			err = errDatabaseWorkspaceClosed
		}
		return DatabaseConnectionInfo{}, err
	}
	if remember && profile.Transport != "local" {
		if err := s.rememberDatabasePassword(profile, password); err != nil {
			ws.database.mu.Unlock()
			session.close()
			return DatabaseConnectionInfo{}, err
		}
		info.HasPassword = true
		session.profile.HasPassword = true
	}
	previous := ws.database.sessions[profileID]
	ws.database.sessions[profileID] = session
	ws.database.mu.Unlock()
	if previous != nil {
		previous.close()
	}
	return info, nil
}

func (s *Service) CloseDatabaseConnection(workspaceID, profileID string) error {
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return err
	}
	ws.closeDatabase(profileID)
	return nil
}

// DatabaseSession returns a pool scoped to the live workspace and saved connection.
func (s *Service) DatabaseSession(workspaceID, profileID, database string) (*sql.DB, context.Context, string, error) {
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return nil, nil, "", err
	}
	ws.database.mu.Lock()
	defer ws.database.mu.Unlock()
	session := ws.database.sessions[profileID]
	if session == nil || session.ctx.Err() != nil {
		return nil, nil, "", fmt.Errorf("数据库尚未连接")
	}
	if database == "" {
		database = session.profile.Database
	}
	if session.profile.Engine == DatabaseSQLite && database != "main" {
		return nil, nil, "", fmt.Errorf("SQLite 连接可使用 main 数据库")
	}
	if session.profile.Engine == DatabaseDuckDB || session.profile.Engine == DatabaseOracle {
		database = session.profile.Database
	}
	pool := session.pools[database]
	if pool == nil {
		if len(session.pools) >= 8 {
			return nil, nil, "", fmt.Errorf("此连接已打开 8 个数据库，请断开后重新连接")
		}
		if strings.ContainsRune(database, 0) {
			return nil, nil, "", fmt.Errorf("数据库名称无效")
		}
		profile := session.profile
		profile.Database = database
		pool, err = s.newDatabasePool(session.ctx, workspaceID, ws, profile, session.password)
		if err != nil {
			return nil, nil, "", err
		}
		session.pools[database] = pool
	}
	return pool, session.ctx, session.profile.Engine, nil
}

func queryDatabaseConnectionInfo(ctx context.Context, pool *sql.DB, profile DatabaseProfile) (DatabaseConnectionInfo, error) {
	info := DatabaseConnectionInfo{ProfileID: profile.ID, Engine: profile.Engine, HasPassword: profile.HasPassword}
	statement := "SELECT version(), current_database()"
	if isMySQLDatabase(profile.Engine) {
		statement = "SELECT version(), COALESCE(database(), '')"
	} else if profile.Engine == DatabaseDoris {
		statement = "SELECT @@version_comment, COALESCE(DATABASE(), '')"
	} else if profile.Engine == DatabaseSQLite {
		statement = "SELECT sqlite_version(), 'main'"
	} else if profile.Engine == DatabaseSQLServer {
		statement = "SELECT CONVERT(varchar(40), SERVERPROPERTY('ProductVersion')), DB_NAME()"
	} else if profile.Engine == DatabaseDuckDB {
		statement = "SELECT version(), current_database()"
	} else if profile.Engine == DatabaseStarRocks {
		statement = "SELECT CURRENT_VERSION(), COALESCE(DATABASE(),'')"
	} else if profile.Engine == DatabaseClickHouse {
		statement = "SELECT version(), currentDatabase()"
	} else if profile.Engine == DatabaseOracle {
		statement = "SELECT (SELECT MAX(version_full) FROM product_component_version WHERE UPPER(product) LIKE 'ORACLE%'), SYS_CONTEXT('USERENV','SERVICE_NAME') FROM dual"
	}
	if err := pool.QueryRowContext(ctx, statement).Scan(&info.Version, &info.Database); err != nil {
		return DatabaseConnectionInfo{}, formatDatabaseConnectionError(ctx, err)
	}
	return info, nil
}

type databaseDialError struct{ error }

func databaseOpeningTimeout(engine string) time.Duration {
	if engine == DatabaseDuckDB || engine == DatabaseClickHouse {
		return 5 * time.Minute
	}
	return databaseConnectTimeout
}

func (s *Service) newDatabasePool(lifetime context.Context, workspaceID string, ws *workspace, profile DatabaseProfile, password string) (*sql.DB, error) {
	return s.newDatabasePoolWithContext(lifetime, lifetime, workspaceID, ws, profile, password)
}

func (s *Service) newDatabasePoolWithContext(operation, lifetime context.Context, workspaceID string, ws *workspace, profile DatabaseProfile, password string) (*sql.DB, error) {
	var tlsConfig *tls.Config
	switch profile.TLSMode {
	case "require":
		// Encrypt the database hop without verifying the remote identity.
		tlsConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	case "verify-full":
		roots, err := databaseRootCAs(profile.TLSRootCA)
		if err != nil {
			return nil, err
		}
		tlsConfig = &tls.Config{ServerName: profile.TLSServerName, RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		ctx, finish := databaseRequestContext(ctx, lifetime)
		defer finish()
		var err error
		// pgx cancellation reuses the actual address returned by RemoteAddr.
		if address == "" || network == "unix" || address == "termferry.invalid:5432" || isMySQLDatabase(profile.Engine) ||
			profile.Engine == DatabaseDoris || profile.Engine == DatabaseSQLServer || databaseAnalyticsEngine(profile.Engine) {
			network, address, err = s.databaseAddress(ctx, workspaceID, ws, profile)
			if err != nil {
				return nil, databaseDialError{err}
			}
		}
		remote, err := ws.dialDatabase(ctx, network, address)
		if err != nil {
			if profile.Transport == "direct" {
				return nil, databaseDialError{fmt.Errorf("无法直接连接数据库地址 %s，尚未验证密码。请检查地址、端口及网络连通性", address)}
			}
			var denied *ssh.OpenChannelError
			if errors.As(err, &denied) && denied.Reason == ssh.Prohibited {
				return nil, databaseDialError{fmt.Errorf("SSH 拒绝数据库转发，尚未验证密码。请检查密钥和 sshd 权限")}
			}
			if network == "unix" {
				return nil, databaseDialError{fmt.Errorf("无法访问远端 Unix Socket，尚未验证密码。请检查路径及 SSH 用户权限")}
			}
			return nil, databaseDialError{fmt.Errorf("SSH 服务器无法访问数据库地址 %s，尚未验证密码。请检查服务器到数据库的网络和端口", address)}
		}
		return newDatabaseTunnel(lifetime, remote, network, address), nil
	}
	var pool *sql.DB
	switch profile.Engine {
	case DatabaseMySQL, DatabaseDoris, DatabaseMariaDB, DatabaseStarRocks:
		config := mysql.NewConfig()
		config.User, config.Passwd, config.DBName = profile.Username, password, profile.Database
		config.Net, config.Addr = "tcp", "termferry.invalid:3306"
		if profile.Transport == "unix" {
			config.Net, config.Addr = "unix", profile.SocketPath
		}
		config.TLS, config.DialFunc = tlsConfig, dial
		config.ParseTime = false
		if profile.Engine == DatabaseDoris {
			// Doris supports MySQL-protocol text parameter interpolation, while
			// its prepared-statement coverage varies by version and SQL command.
			config.InterpolateParams = true
		}
		config.Timeout = databaseConnectTimeout
		config.ReadTimeout, config.WriteTimeout = time.Minute, time.Minute
		connector, err := mysql.NewConnector(config)
		if err != nil {
			return nil, fmt.Errorf("MySQL 连接配置无效")
		}
		pool = sql.OpenDB(connector)
	case DatabaseSQLite:
		return openSQLiteDatabase(profile.LocalPath)
	case DatabaseDuckDB, DatabaseClickHouse:
		return s.openDatabaseComponent(operation, lifetime, profile, password, tlsConfig, dial)
	case DatabaseOracle:
		pool = openOracleDatabase(profile, password, tlsConfig, dial)
	case DatabaseSQLServer:
		pool = openSQLServerDatabase(profile, password, tlsConfig, dial)
	case DatabasePostgres:
		// A fixed bootstrap string keeps application credentials out of pgx
		// parsing and bypasses .pgpass. Replace all connection values below.
		config, err := pgx.ParseConfig("host=termferry.invalid port=5432 user=termferry dbname=postgres password=unused sslmode=disable sslcertmode=disable sslnegotiation=postgres target_session_attrs=any connect_timeout=10 min_protocol_version=3.0 max_protocol_version=3.0 channel_binding=prefer")
		if err != nil {
			return nil, fmt.Errorf("PostgreSQL 连接配置无效")
		}
		config.User, config.Password, config.Database = profile.Username, password, profile.Database
		config.KerberosSrvName, config.KerberosSpn, config.RequireAuth = "", "", ""
		config.RuntimeParams = map[string]string{"client_encoding": "UTF8"}
		config.TLSConfig, config.DialFunc, config.Fallbacks = tlsConfig, dial, nil
		config.ConnectTimeout = databaseConnectTimeout
		config.DefaultQueryExecMode = pgx.QueryExecModeExec
		config.LookupFunc = func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
		pool = stdlib.OpenDB(*config)
	default:
		return nil, fmt.Errorf("不支持此数据库引擎")
	}
	pool.SetMaxOpenConns(4)
	pool.SetMaxIdleConns(1)
	pool.SetConnMaxIdleTime(2 * time.Minute)
	pool.SetConnMaxLifetime(10 * time.Minute)
	return pool, nil
}

func (s *Service) databaseAddress(ctx context.Context, workspaceID string, ws *workspace, profile DatabaseProfile) (network, address string, err error) {
	switch profile.Transport {
	case "unix":
		return "unix", profile.SocketPath, nil
	case "docker":
		var id string
		if profile.ContainerName == "" && profile.ComposeService == "" {
			id = profile.ContainerID
		} else {
			containers, err := listDockerContainers(ctx, ws.conn)
			if err != nil {
				return "", "", err
			}
			id, err = chooseDatabaseContainer(containers, profile)
			if err != nil {
				return "", "", err
			}
		}
		inspect, err := inspectDatabaseDocker(ctx, ws, id)
		if err != nil {
			return "", "", err
		}
		host, port, err := dockerDatabaseAddress(inspect, profile.DockerNetwork, profile.Port)
		if err != nil {
			return "", "", err
		}
		return "tcp", net.JoinHostPort(host, strconv.Itoa(port)), nil
	default:
		return "tcp", net.JoinHostPort(profile.Host, strconv.Itoa(profile.Port)), nil
	}
}

type databaseTunnel struct {
	net.Conn
	peer   net.Conn
	remote net.Conn
	addr   net.Addr
	stop   func() bool
	once   sync.Once
}

type databaseEndpoint struct{ network, address string }

func (addr databaseEndpoint) Network() string { return addr.network }
func (addr databaseEndpoint) String() string  { return addr.address }

func newDatabaseTunnel(ctx context.Context, remote net.Conn, network, address string) net.Conn {
	driver, pipe := net.Pipe()
	conn := &databaseTunnel{
		Conn: driver, peer: pipe, remote: remote,
		addr: databaseEndpoint{network: network, address: address},
	}
	conn.stop = context.AfterFunc(ctx, conn.shutdown)
	go func() {
		_, _ = io.Copy(pipe, remote)
		// Closing the peer presents a normal EOF to the driver. Closing
		// the driver's endpoint here would turn a complete response into
		// io.ErrClosedPipe when a server closes immediately after a reply.
		_ = pipe.Close()
		_ = remote.Close()
	}()
	go func() {
		_, _ = io.Copy(remote, pipe)
		_ = pipe.Close()
		_ = remote.Close()
	}()
	return conn
}

func (conn *databaseTunnel) RemoteAddr() net.Addr { return conn.addr }

func (conn *databaseTunnel) shutdown() {
	conn.once.Do(func() {
		_ = conn.Conn.Close()
		_ = conn.peer.Close()
		_ = conn.remote.Close()
	})
}

func (conn *databaseTunnel) Close() error {
	conn.stop()
	conn.shutdown()
	return nil
}

func formatDatabaseConnectionError(ctx context.Context, err error) error {
	switch ctx.Err() {
	case context.Canceled:
		return fmt.Errorf("数据库连接已取消")
	case context.DeadlineExceeded:
		return fmt.Errorf("数据库连接或握手超时")
	}
	var dial databaseDialError
	if errors.As(err, &dial) {
		return dial.error
	}
	var myErr *mysql.MySQLError
	var pgErr *pgconn.PgError
	var sqlServerErr interface{ SQLErrorNumber() int32 }
	var hostErr x509.HostnameError
	var rootErr x509.UnknownAuthorityError
	var verificationError *tls.CertificateVerificationError
	var tlsRecord tls.RecordHeaderError
	var tlsAlert tls.AlertError
	switch {
	case errors.As(err, &myErr):
		// Never expose server-provided text, which can contain user and host data.
		switch myErr.Number {
		case 1044:
			return fmt.Errorf("已收到 MySQL 响应（错误 1044），账号无权访问指定数据库。请检查初始数据库名称及账号授权")
		case 1045:
			message := strings.TrimSpace(myErr.Message)
			switch {
			case strings.HasSuffix(message, "(using password: YES)"):
				return fmt.Errorf("已收到 MySQL 响应（错误 1045），认证失败，登录被拒绝。已使用密码，请检查用户名、密码及账号允许的来源主机")
			case strings.HasSuffix(message, "(using password: NO)"):
				return fmt.Errorf("已收到 MySQL 响应（错误 1045），认证失败，登录被拒绝。未使用密码，请检查是否需要填写数据库密码")
			}
			return fmt.Errorf("已收到 MySQL 响应（错误 1045），认证失败，登录被拒绝。请检查用户名、密码及账号允许的来源主机")
		case 1130:
			return fmt.Errorf("已收到 MySQL 响应（错误 1130），当前来源主机不允许连接。请检查数据库允许的客户端主机")
		case 1698:
			return fmt.Errorf("已收到 MySQL 响应（错误 1698），登录被拒绝。请检查账号允许的登录来源及认证方式，例如是否要求使用 Unix Socket")
		case 1049:
			return fmt.Errorf("已收到 MySQL 响应（错误 1049），找不到指定的 MySQL 数据库。请检查初始数据库名称")
		case 3159:
			return fmt.Errorf("已收到 MySQL 响应（错误 3159），MySQL 要求加密连接，请检查 TLS 模式")
		case 1129:
			return fmt.Errorf("已收到 MySQL 响应（错误 1129），来源主机因连接错误过多被阻止，请联系数据库管理员")
		case 3118:
			return fmt.Errorf("已收到 MySQL 响应（错误 3118），账号已锁定，请联系数据库管理员解锁")
		case 1820:
			return fmt.Errorf("已收到 MySQL 响应（错误 1820），账号需要重置密码，请先修改数据库密码")
		case 1862:
			return fmt.Errorf("已收到 MySQL 响应（错误 1862），账号密码已过期，请先修改数据库密码")
		case 1251:
			return fmt.Errorf("已收到 MySQL 响应（错误 1251），客户端不支持服务器要求的认证协议，请检查账号的认证插件及客户端兼容性")
		case 1524:
			return fmt.Errorf("已收到 MySQL 响应（错误 1524），服务器未加载所需插件，请联系管理员检查认证插件配置")
		default:
			return fmt.Errorf("已收到 MySQL 响应（错误 %d），数据库返回错误，请根据错误码检查服务器日志", myErr.Number)
		}
	case errors.As(err, &pgErr):
		switch {
		case strings.HasPrefix(pgErr.Code, "28"):
			return fmt.Errorf("PostgreSQL 数据库认证失败，请检查账号、密码及 pg_hba.conf 规则")
		case pgErr.Code == "3D000":
			return fmt.Errorf("找不到指定的 PostgreSQL 数据库")
		}
	case errors.As(err, &sqlServerErr):
		switch sqlServerErr.SQLErrorNumber() {
		case 18456, 18452:
			return fmt.Errorf("SQL Server 数据库认证失败，请检查账号、密码及认证模式")
		case 4060:
			return fmt.Errorf("无法打开指定的 SQL Server 数据库")
		}
	case errors.As(err, &hostErr), errors.As(err, &rootErr), errors.As(err, &verificationError),
		errors.As(err, &tlsRecord), errors.As(err, &tlsAlert), errors.Is(err, mysql.ErrNoTLS),
		strings.Contains(err.Error(), "server refused TLS connection"), strings.Contains(err.Error(), "tls:"):
		return fmt.Errorf("数据库 TLS 握手或证书校验失败，请检查 TLS 模式、证书主机名和根证书")
	}
	return fmt.Errorf("数据库握手失败，请检查引擎、端口和连接设置")
}
