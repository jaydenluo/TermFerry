//go:build sync_postgres

package service

import (
	"bytes"
	"io"
	"net"
	"sync/atomic"
	"testing"
)

// Forward a real PostgreSQL session. Drop the COMMIT request (1) or the
// server's successful CommandComplete response (2), without touching SQLite.
func syncDisconnectProxy(t *testing.T, server string) (int, *atomic.Int32) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var fault atomic.Int32
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				db, err := net.Dial("tcp", server)
				if err != nil {
					client.Close()
					return
				}
				forward := func(dst, src net.Conn, mode int32, marker string) {
					defer client.Close()
					defer db.Close()
					buf := make([]byte, 32768)
					for {
						n, err := src.Read(buf)
						if bytes.Contains(bytes.ToLower(buf[:n]), []byte(marker)) && fault.CompareAndSwap(mode, 0) {
							return
						}
						if _, e := io.Copy(dst, bytes.NewReader(buf[:n])); e != nil || err != nil {
							return
						}
					}
				}
				go forward(client, db, 2, "commit\x00")
				forward(db, client, 1, "commit\x00")
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, &fault
}
