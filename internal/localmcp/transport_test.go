package localmcp

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func startBridge(t *testing.T, in io.Reader, out io.Writer) (net.Conn, *bufio.Reader, <-chan error) {
	t.Helper()
	dir := t.TempDir()
	listener, endpoint, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	deadline := time.Now().Add(4 * time.Second)
	listener.(*net.TCPListener).SetDeadline(deadline)
	done := make(chan error, 1)
	go func() { done <- Bridge(dir, in, out) }()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	reader, err := Authenticate(conn, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(deadline)
	return conn, reader, done
}

func bridgeResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("bridge did not stop")
		return nil
	}
}

func TestBridgeDrainsAfterEOF(t *testing.T) {
	var out bytes.Buffer
	conn, reader, done := startBridge(t, strings.NewReader("request\n"), &out)
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != "request\n" {
		t.Fatal(string(data), err)
	}
	if _, err = io.WriteString(conn, "last response\n"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err = bridgeResult(t, done); err != nil {
		t.Fatal(err)
	}
	if out.String() != "last response\n" {
		t.Fatal(out.String())
	}
}

func TestBridgeInputError(t *testing.T) {
	want := errors.New("stdin failed")
	_, _, done := startBridge(t, iotest.ErrReader(want), io.Discard)
	if err := bridgeResult(t, done); !errors.Is(err, want) {
		t.Fatal(err)
	}
}

func TestBridgeOutputErrorInterruptsInput(t *testing.T) {
	in, writer := io.Pipe()
	defer writer.Close()
	want := errors.New("stdout failed")
	out, receiver := io.Pipe()
	out.CloseWithError(want)
	conn, _, done := startBridge(t, in, receiver)
	if _, err := io.WriteString(conn, "response\n"); err != nil {
		t.Fatal(err)
	}
	if err := bridgeResult(t, done); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("late")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

func TestBridgeDrainTimeout(t *testing.T) {
	_, _, done := startBridge(t, strings.NewReader(""), io.Discard)
	var timeout net.Error
	if err := bridgeResult(t, done); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("expected timeout waiting for desktop EOF, got %v", err)
	}
}

func TestBridgeDesktopDisconnectInterruptsInput(t *testing.T) {
	in, writer := io.Pipe()
	defer writer.Close()
	conn, _, done := startBridge(t, in, io.Discard)
	conn.Close()
	if err := bridgeResult(t, done); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("late")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
