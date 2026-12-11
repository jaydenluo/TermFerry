package sshx

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestProxyAuthentication(t *testing.T) {
	const target = "target.test:22"
	for _, tc := range []struct {
		scheme string
		reply  func(net.Conn) error
	}{
		{"http", func(conn net.Conn) error {
			req, err := http.ReadRequest(bufio.NewReader(conn))
			if err != nil {
				return err
			}
			if req.Method != "CONNECT" || req.Host != target || req.Header.Get("Authorization") != "" {
				return fmt.Errorf("unexpected CONNECT request")
			}
			if req.Header.Get("Proxy-Authorization") != "Basic dXNlcjpwQHNzOi8=" {
				return fmt.Errorf("incorrect proxy authentication header")
			}
			_, err = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\nSSH")
			return err
		}},
		{"socks5h", func(conn net.Conn) error {
			exchanges := []struct{ want, response []byte }{
				{[]byte{5, 2, 0, 2}, []byte{5, 2}},
				{append([]byte{1, 4, 'u', 's', 'e', 'r', 6}, []byte("p@ss:/")...), []byte{1, 0}},
				{append(append([]byte{5, 1, 0, 3, 11}, []byte("target.test")...), 0, 22),
					append([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 22}, []byte("SSH")...)},
			}
			for _, exchange := range exchanges {
				got := make([]byte, len(exchange.want))
				if _, err := io.ReadFull(conn, got); err != nil {
					return err
				}
				if !bytes.Equal(got, exchange.want) {
					return fmt.Errorf("unexpected SOCKS5 request")
				}
				if _, err := conn.Write(exchange.response); err != nil {
					return err
				}
			}
			return nil
		}},
	} {
		t.Run(tc.scheme, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			result := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					result <- err
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				result <- tc.reply(conn)
			}()
			endpoint, err := ParseProxy((&url.URL{
				Scheme: tc.scheme, Host: listener.Addr().String(), User: url.UserPassword("user", "p@ss:/"),
			}).String())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			conn, err := dialEntry(ctx, target, endpoint)
			if serverErr := <-result; serverErr != nil {
				t.Fatal(serverErr)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			banner := make([]byte, 3)
			if _, err := io.ReadFull(conn, banner); err != nil || string(banner) != "SSH" {
				t.Fatalf("tunnel banner = %q, error = %v", banner, err)
			}
		})
	}
}
