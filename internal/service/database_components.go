package service

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"termferry/internal/dbcomponent"
)

// SetDatabaseComponentVersion binds optional components to the desktop release.
func (s *Service) SetDatabaseComponentVersion(version string) { s.databaseComponentVersion = version }

func (s *Service) openDatabaseComponent(ctx, lifetime context.Context, profile DatabaseProfile, password string, tlsConfig *tls.Config, dial sqlServerSSHDialer) (*sql.DB, error) {
	if profile.Engine == DatabaseDuckDB {
		if strings.ContainsAny(profile.LocalPath, "?\x00") {
			return nil, fmt.Errorf("DuckDB 文件路径包含不受支持的字符")
		}
		info, err := os.Stat(profile.LocalPath)
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("请选择存在的 DuckDB 数据库文件")
		}
	}
	path, err := dbcomponent.Ensure(ctx, s.dataDir, s.databaseComponentVersion, profile.Engine)
	if err != nil {
		return nil, fmt.Errorf("%s component: %w", profile.Engine, err)
	}
	if profile.Engine == DatabaseDuckDB {
		return dbcomponent.Open(path, dbcomponent.Config{Path: profile.LocalPath}, nil), nil
	}
	// The parent keeps ownership of SSH routing and TLS verification. A random
	// capability authenticates the private loopback relay before it dials.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		_ = listener.Close()
		return nil, err
	}
	secret := hex.EncodeToString(token)
	relayCtx, cancel := context.WithCancel(lifetime)
	go func() {
		defer listener.Close()
		stop := context.AfterFunc(relayCtx, func() { _ = listener.Close() })
		defer stop()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go relayDatabaseComponent(relayCtx, conn, secret, tlsConfig, dial)
		}
	}()
	return dbcomponent.Open(path, dbcomponent.Config{Address: listener.Addr().String(), Token: secret, Database: profile.Database, User: profile.Username, Password: password}, func() error { cancel(); _ = listener.Close(); return nil }), nil
}

func relayDatabaseComponent(ctx context.Context, local net.Conn, secret string, tlsConfig *tls.Config, dial sqlServerSSHDialer) {
	defer local.Close()
	stopLocal := context.AfterFunc(ctx, func() { _ = local.Close() })
	defer stopLocal()
	_ = local.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, len(secret))
	if _, err := io.ReadFull(local, buf); err != nil || subtle.ConstantTimeCompare(buf, []byte(secret)) != 1 {
		return
	}
	_ = local.SetReadDeadline(time.Time{})
	remote, err := dial(ctx, "tcp", "termferry.invalid:8123")
	if err != nil {
		return
	}
	defer remote.Close()
	stopRemote := context.AfterFunc(ctx, func() { _ = remote.Close() })
	defer stopRemote()
	var upstream net.Conn = remote
	if tlsConfig != nil {
		tlsConn := tls.Client(remote, tlsConfig)
		handshake, cancel := context.WithTimeout(ctx, databaseConnectTimeout)
		err := tlsConn.HandshakeContext(handshake)
		cancel()
		if err != nil {
			return
		}
		upstream = tlsConn
	}
	finished := make(chan struct{})
	go func() { _, _ = io.Copy(upstream, local); _ = remote.Close(); close(finished) }()
	_, _ = io.Copy(local, upstream)
	_ = local.Close()
	<-finished
}
