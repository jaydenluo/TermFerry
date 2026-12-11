package service

import (
	"io"
	"net"
	"testing"
	"time"
)

func TestProbeServerLatency(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	open, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	go func() {
		conn, err := open.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// Simulate a proxy accepting TCP immediately while the server replies later.
		time.Sleep(100 * time.Millisecond)
		_, _ = io.WriteString(conn, "test banner\r\nSSH-2.0-TestSSH\r\n")
	}()
	closed, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closed.Addr().(*net.TCPAddr).Port
	_ = closed.Close()

	reachable, err := svc.AddServer(ServerInput{Alias: "reachable", Host: "127.0.0.1", Port: open.Addr().(*net.TCPAddr).Port, User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	unreachable, err := svc.AddServer(ServerInput{Alias: "unreachable", Host: "127.0.0.1", Port: closedPort, User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	results, err := svc.ProbeServerLatency([]string{reachable.ID, unreachable.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].ServerID != reachable.ID || results[0].Error != "" ||
		results[1].ServerID != unreachable.ID || results[1].Error == "" {
		t.Fatalf("unexpected probe results: %+v", results)
	}
	if results[0].Millis < 90 {
		t.Fatalf("probe measured only TCP establishment: %+v", results[0])
	}
}

func TestProbeServerLatencyRejectsNonSSH(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
	}()
	server, err := svc.AddServer(ServerInput{Alias: "nonssh", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	results, err := svc.ProbeServerLatency([]string{server.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Error == "" {
		t.Fatalf("accepted non SSH service: %+v", results)
	}
}
