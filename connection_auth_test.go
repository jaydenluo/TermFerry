package main

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"termferry/internal/service"
)

func TestCancelServerConnectionTest(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	app := NewApp(svc)
	app.ctx = t.Context()

	app.CancelServerConnectionTest("before")
	if _, err := app.TestServerConnection(service.ServerInput{}, "before"); !errors.Is(err, context.Canceled) {
		t.Fatalf("early cancellation: %v", err)
	}

	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_ = listener.SetDeadline(time.Now().Add(3 * time.Second))
	input := service.ServerInput{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, User: "test", Password: "test"}
	done := make(chan error, 1)
	go func() {
		_, err := app.TestServerConnection(input, "during")
		done <- err
	}()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	app.CancelServerConnectionTest("during")
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("pending SSH handshake: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not interrupt the pending SSH handshake")
	}
}
