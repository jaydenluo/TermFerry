package sshx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/net/proxy"
)

// Route 指定 SSH 连接的入口代理和按顺序使用的跳板。
type Route struct {
	Proxy *url.URL
	Hops  []Hop
}

type Hop struct {
	Target  Target
	Options Options
}

// ParseProxy 校验代理地址。代理配置存于数据库，所以这里只接受无凭据地址。
func ParseProxy(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err == nil && u.Hostname() != "" && u.User == nil && u.Path == "" &&
		u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery {
		port, portErr := strconv.Atoi(u.Port())
		if portErr == nil && port > 0 && port <= 65535 {
			switch u.Scheme {
			case "http", "socks", "socks5":
				return u, nil
			}
		}
	}
	return nil, fmt.Errorf("代理地址须为 http://主机:端口 或 socks5://主机:端口，且不包含账号密码")
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func dialEntry(ctx context.Context, addr string, endpoint *url.URL) (net.Conn, error) {
	dialer := &net.Dialer{}
	if endpoint == nil {
		return dialer.DialContext(ctx, "tcp", addr)
	}
	if endpoint.Scheme != "http" {
		socks, err := proxy.SOCKS5("tcp", endpoint.Host, nil, dialer)
		if err != nil {
			return nil, err
		}
		return socks.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
	}
	conn, err := dialer.DialContext(ctx, "tcp", endpoint.Host)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = conn.Close()
		}
	}()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr}
	if err = req.Write(conn); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	var res *http.Response
	res, err = http.ReadResponse(reader, req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		err = fmt.Errorf("HTTP 代理拒绝连接（状态码 %d）", res.StatusCode)
		return nil, err
	}
	return bufferedConn{Conn: conn, reader: reader}, nil
}

func connectRoute(parent context.Context, addr string, config *ssh.ClientConfig, route *Route, timeout, heartbeat time.Duration) (*ssh.Client, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	entry := addr
	var endpoint *url.URL
	var hops []Hop
	if route != nil {
		endpoint, hops = route.Proxy, route.Hops
		if len(hops) > 0 {
			entry = targetAddress(hops[0].Target)
		}
	}

	raw, err := dialEntry(ctx, entry, endpoint)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	// 底层 TCP 的截止时间覆盖代理、每一跳及目标的 SSH 握手。
	if err := raw.SetDeadline(deadline); err != nil {
		_ = raw.Close()
		return nil, err
	}
	connected := false
	defer func() {
		if !connected {
			_ = raw.Close()
		}
	}()
	var transport net.Conn = raw
	for index, hop := range hops {
		hopConfig, _, _, err := clientConfig(hop.Target, hop.Options)
		if err != nil {
			return nil, fmt.Errorf("第 %d 跳认证配置: %w", index+1, err)
		}
		relay, err := handshake(transport, targetAddress(hop.Target), hopConfig)
		if err != nil {
			return nil, fmt.Errorf("第 %d 跳 SSH 登录: %w", index+1, err)
		}
		next := addr
		if index+1 < len(hops) {
			next = targetAddress(hops[index+1].Target)
		}
		transport, err = relay.Dial("tcp", next)
		if err != nil {
			return nil, fmt.Errorf("第 %d 跳转发到 %s: %w", index+1, next, err)
		}
	}
	client, err := handshake(transport, addr, config)
	if err != nil {
		return nil, err
	}
	if !stop() || ctx.Err() != nil {
		_ = client.Close()
		return nil, ctx.Err()
	}
	// The peer can close immediately after successful authentication.
	_ = raw.SetDeadline(time.Time{})
	connected = true

	done := make(chan struct{})
	go func() {
		_ = client.Wait()
		_ = raw.Close()
		close(done)
	}()
	if heartbeat > 0 {
		go keepAlive(client, done, heartbeat, timeout)
	}
	return client, nil
}

func targetAddress(t Target) string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }

var errEarlyHandshakeClosed = errors.New("SSH transport closed before host key verification")

func handshake(transport net.Conn, addr string, config *ssh.ClientConfig) (*ssh.Client, error) {
	var hostKeySeen atomic.Bool
	attempt := *config
	if config.HostKeyCallback != nil {
		attempt.HostKeyCallback = func(host string, remote net.Addr, key ssh.PublicKey) error {
			hostKeySeen.Store(true)
			return config.HostKeyCallback(host, remote, key)
		}
	}
	conn, channels, requests, err := ssh.NewClientConn(transport, addr, &attempt)
	if err != nil {
		if !hostKeySeen.Load() && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
			errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)) {
			return nil, earlyHandshakeError{err}
		}
		return nil, err
	}
	return ssh.NewClient(conn, channels, requests), nil
}

type earlyHandshakeError struct{ error }

func (e earlyHandshakeError) Unwrap() error        { return e.error }
func (e earlyHandshakeError) Is(target error) bool { return target == errEarlyHandshakeClosed }

func keepAlive(client *ssh.Client, done <-chan struct{}, interval, timeout time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			timer := time.AfterFunc(timeout, func() { _ = client.Close() })
			_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
			timer.Stop()
			if err != nil {
				return
			}
		}
	}
}
