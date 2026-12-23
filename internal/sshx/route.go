package sshx

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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

type RouteTiming struct {
	Stage   string `json:"stage"`
	Hop     int    `json:"hop,omitempty"`
	Address string `json:"address"`
	Millis  int64  `json:"millis"`
}

// ParseProxy validates a proxy endpoint without including credentials in errors.
func ParseProxy(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err == nil && u.Hostname() != "" && (u.Path == "" || u.Path == "/") &&
		u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery {
		port, portErr := strconv.Atoi(u.Port())
		if portErr == nil && port > 0 && port <= 65535 {
			switch u.Scheme {
			case "http", "https", "socks", "socks5", "socks5h":
				if u.User != nil {
					username := u.User.Username()
					password, _ := u.User.Password()
					switch {
					case username == "" || password == "":
						return nil, errors.New("请输入代理用户名和密码")
					case u.Scheme == "http" || u.Scheme == "https":
						if strings.Contains(username, ":") {
							return nil, errors.New("HTTP 代理用户名不能包含冒号")
						}
					case len(username) > 255 || len(password) > 255:
						return nil, errors.New("SOCKS5 代理的用户名和密码各最多 255 字节")
					}
				}
				u.Path, u.RawPath = "", ""
				return u, nil
			}
		}
	}
	return nil, errors.New("请输入有效的 HTTP、HTTPS 或 SOCKS5 代理地址和端口")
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
	if endpoint.Scheme != "http" && endpoint.Scheme != "https" {
		var auth *proxy.Auth
		if endpoint.User != nil {
			password, _ := endpoint.User.Password()
			auth = &proxy.Auth{User: endpoint.User.Username(), Password: password}
		}
		socks, err := proxy.SOCKS5("tcp", endpoint.Host, auth, dialer)
		if err != nil {
			return nil, err
		}
		conn, err := socks.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("SOCKS5 代理连接失败: %w", err)
		}
		return conn, nil
	}
	return dialHTTPProxy(ctx, dialer, addr, endpoint)
}

func dialHTTPProxy(ctx context.Context, dialer *net.Dialer, addr string, endpoint *url.URL) (net.Conn, error) {
	raw, err := dialer.DialContext(ctx, "tcp", endpoint.Host)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	success := false
	defer func() {
		if !success {
			_ = raw.Close()
		}
	}()
	deadline, _ := ctx.Deadline()
	_ = raw.SetDeadline(deadline)
	var conn net.Conn = raw
	if endpoint.Scheme == "https" {
		secure := tls.Client(raw, &tls.Config{ServerName: endpoint.Hostname(), MinVersion: tls.VersionTLS12})
		if err := secure.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		conn = secure
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: make(http.Header)}
	if endpoint.User != nil {
		password, _ := endpoint.User.Password()
		token := base64.StdEncoding.EncodeToString([]byte(endpoint.User.Username() + ":" + password))
		req.Header.Set("Proxy-Authorization", "Basic "+token)
	}
	if err = req.Write(conn); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	var res *http.Response
	res, err = http.ReadResponse(reader, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("无法读取 HTTP 代理响应")
	}
	if res.StatusCode == http.StatusProxyAuthRequired {
		return nil, errors.New("HTTP 代理需要认证或拒绝了所填凭据（407）")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP 代理拒绝连接（状态码 %d）", res.StatusCode)
	}
	if !stop() || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	success = true
	return bufferedConn{Conn: conn, reader: reader}, nil
}

// openRoute establishes a transport to the target without starting its SSH handshake.
func openRoute(ctx context.Context, addr string, route *Route, timings *[]RouteTiming, progress ConnectionProgress) (net.Conn, net.Conn, func() bool, error) {
	entry := addr
	var endpoint *url.URL
	var hops []Hop
	if route != nil {
		endpoint, hops = route.Proxy, route.Hops
		if len(hops) > 0 {
			entry = targetAddress(hops[0].Target)
		}
	}

	if endpoint != nil {
		progress.Report("proxy")
	} else if len(hops) > 0 {
		progress.Report("jump")
	} else {
		progress.Report("network")
	}
	entryStart := time.Now()
	raw, err := dialEntry(ctx, entry, endpoint)
	if err != nil {
		return nil, nil, nil, err
	}
	if timings != nil && endpoint != nil {
		*timings = append(*timings, RouteTiming{Stage: "proxy", Address: endpoint.Host, Millis: time.Since(entryStart).Milliseconds()})
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	success := false
	defer func() {
		if !success {
			stop()
			_ = raw.Close()
		}
	}()
	deadline, _ := ctx.Deadline()
	// The entry connection bounds I/O through every nested SSH channel.
	if err := raw.SetDeadline(deadline); err != nil {
		return nil, nil, nil, err
	}
	var transport net.Conn = raw
	for index, hop := range hops {
		progress.Report("jump")
		start := time.Now()
		if index == 0 && endpoint == nil {
			start = entryStart
		}
		hopConfig, _, _, err := clientConfig(hop.Target, hop.Options)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("第 %d 跳认证配置: %w", index+1, err)
		}
		relay, err := handshake(transport, targetAddress(hop.Target), hopConfig)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("第 %d 跳 SSH 登录: %w", index+1, err)
		}
		next := addr
		if index+1 < len(hops) {
			next = targetAddress(hops[index+1].Target)
		}
		transport, err = relay.Dial("tcp", next)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("第 %d 跳转发到 %s: %w", index+1, next, err)
		}
		if timings != nil {
			*timings = append(*timings, RouteTiming{Stage: "jump", Hop: index + 1, Address: targetAddress(hop.Target), Millis: time.Since(start).Milliseconds()})
		}
	}
	success = true
	return transport, raw, stop, nil
}

func connectRoute(parent context.Context, addr string, config *ssh.ClientConfig, route *Route, timeout, heartbeat time.Duration, observe func([]RouteTiming), progress ConnectionProgress) (*ssh.Client, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	start := time.Now()
	var timings []RouteTiming
	var stages *[]RouteTiming
	if observe != nil {
		stages = &timings
	}
	transport, raw, stop, err := openRoute(ctx, addr, route, stages, progress)
	if err != nil {
		return nil, err
	}
	defer stop()
	connected := false
	defer func() {
		if !connected {
			_ = raw.Close()
		}
	}()
	targetStart := start
	if len(timings) > 0 {
		targetStart = time.Now()
	}
	progress.Report("handshake")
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
	if observe != nil {
		observe(append(timings, RouteTiming{Stage: "target", Address: addr, Millis: time.Since(targetStart).Milliseconds()}))
	}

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
