package service

import (
	"net"
	"testing"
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
}
