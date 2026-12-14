package terminal

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Stream 是可以被 WebSocket 桥接的字节流会话。
type Stream interface {
	// Read 从远端读取输出，返回 io.EOF 表示会话结束
	Read(p []byte) (int, error)
	// Write 写入用户输入
	Write(p []byte) (int, error)
	// Close 关闭会话
	Close() error
}

// StreamProvider 按终端 ID 取出流会话。
type StreamProvider func(terminalID string) (Stream, bool)

// Server 是终端 WebSocket 服务。
//
// 为什么单独起一个服务而不是挂在 Wails 的 AssetServer 上：
// 开发模式下 AssetServer 会把请求代理到 Vite，WebSocket 升级请求容易出问题；
// 独立端口则开发与正式版行为完全一致。
type Server struct {
	provider StreamProvider

	mu       sync.Mutex
	sessions map[string]*Session

	listener net.Listener
	server   *http.Server
	addr     string
	token    string
	upgrader websocket.Upgrader
}

// Session 是一个 WebSocket 与远端流的桥接。
type Session struct {
	ID     string
	Stream Stream

	closeOnce sync.Once
	done      chan struct{}
}

// Close 关闭会话与远端流。
func (s *Session) Close() {
	s.closeOnce.Do(func() {
		close(s.done)
		_ = s.Stream.Close()
	})
}

// New 创建终端 WebSocket 服务。
func New(provider StreamProvider, assetPort string) *Server {
	return &Server{
		provider: provider,
		sessions: map[string]*Session{},
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin: func(r *http.Request) bool {
				return allowedOrigin(r.Header.Get("Origin"), assetPort)
			},
		},
	}
}

func allowedOrigin(origin, assetPort string) bool {
	switch origin {
	case "", "null", "wails://wails", "http://wails.localhost",
		"http://localhost:34115", "http://127.0.0.1:34115",
		"http://localhost:5173", "http://127.0.0.1:5173":
		// Native clients and WebKit opaque origins still require the bridge token.
		return true
	}
	port, err := strconv.ParseUint(assetPort, 10, 16)
	if err != nil || port == 0 {
		return false
	}
	// Wails appends the asset server port to its WebView origin in development builds.
	host := net.JoinHostPort("wails.localhost", strconv.FormatUint(port, 10))
	return origin == "wails://"+host || origin == "http://"+host
}

// Start 在本地随机端口启动服务，返回实际监听的地址。
func (s *Server) Start() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("启动终端通道失败: %w", err)
	}
	mux := http.NewServeMux()
	s.token = rand.Text()
	mux.HandleFunc("GET /{token}/terminal/{id}", s.handleTerminal)
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})

	s.listener = ln
	s.addr = ln.Addr().String()
	s.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		_ = s.server.Serve(ln)
	}()
	return s.addr, nil
}

// Addr 返回服务监听地址。
func (s *Server) Addr() string { return s.addr }

// WSURL 返回前端可用的 WebSocket 基地址。
func (s *Server) WSURL() string {
	if s.addr == "" {
		return ""
	}
	return "ws://" + s.addr + "/" + s.token
}

// Stop 关闭服务与所有会话。
func (s *Server) Stop() {
	s.mu.Lock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.sessions = map[string]*Session{}
	s.mu.Unlock()

	for _, sess := range sessions {
		sess.Close()
	}
	if s.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.server.Shutdown(ctx)
	}
}

// handleTerminal upgrades requests for /{token}/terminal/{id}.
func (s *Server) handleTerminal(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.PathValue("token")), []byte(s.token)) != 1 || !s.upgrader.CheckOrigin(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")

	stream, ok := s.provider(id)
	if !ok {
		http.Error(w, "终端不存在或已关闭", http.StatusNotFound)
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(1 << 20)

	session := &Session{ID: id, Stream: stream, done: make(chan struct{})}
	s.mu.Lock()
	s.sessions[id] = session
	s.mu.Unlock()

	go s.pumpStreamToWS(session, conn)
	go s.pumpWSToStream(session, conn)
}

// pumpStreamToWS 把远端输出转发到浏览器。
func (s *Server) pumpStreamToWS(session *Session, conn *websocket.Conn) {
	defer func() {
		session.Close()
		_ = conn.Close()
	}()

	buf := make([]byte, 8192)
	for {
		select {
		case <-session.done:
			return
		default:
		}

		n, err := session.Stream.Read(buf)
		if n > 0 {
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if werr := conn.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			// 会话结束：给前端一个结束标记
			_ = conn.WriteMessage(websocket.TextMessage, []byte("\r\n\x1b[90m[会话已结束]\x1b[0m\r\n"))
			return
		}
	}
}

// pumpWSToStream 把浏览器输入转发到远端。
func (s *Server) pumpWSToStream(session *Session, conn *websocket.Conn) {
	defer func() {
		session.Close()
		_ = conn.Close()
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if len(data) == 0 {
			continue
		}
		if _, werr := session.Stream.Write(data); werr != nil {
			return
		}
	}
}
