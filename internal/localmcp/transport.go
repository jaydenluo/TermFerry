package localmcp

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

type Endpoint struct {
	Address string `json:"address"`
	Token   string `json:"token"`
}

func endpointPath(dataDir string) string { return filepath.Join(dataDir, "mcp-runtime.json") }

// Listen binds only IPv4 loopback. The per-run secret lives in a private
// desktop runtime file, never in MCP client settings or protocol output.
func Listen(dataDir string) (net.Listener, Endpoint, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, Endpoint{}, err
	}
	var nonce [32]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		listener.Close()
		return nil, Endpoint{}, err
	}
	endpoint := Endpoint{Address: listener.Addr().String(), Token: hex.EncodeToString(nonce[:])}
	data, err := json.Marshal(endpoint)
	if err == nil {
		err = atomicWrite(endpointPath(dataDir), data, 0600, true)
	}
	if err != nil {
		listener.Close()
		return nil, Endpoint{}, err
	}
	return listener, endpoint, nil
}

func RemoveEndpoint(dataDir string, endpoint Endpoint) {
	current, err := readEndpoint(dataDir)
	if err == nil && current == endpoint {
		_ = os.Remove(endpointPath(dataDir))
	}
}

func readEndpoint(dataDir string) (Endpoint, error) {
	var ep Endpoint
	path := endpointPath(dataDir)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || privateRuntimeFile(info) != nil {
		return ep, errors.New("TermFerry local MCP is disabled or unavailable")
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &ep) != nil {
		return ep, errors.New("Invalid TermFerry MCP endpoint")
	}
	host, _, err := net.SplitHostPort(ep.Address)
	if err != nil || host != "127.0.0.1" || len(ep.Token) != 64 {
		return ep, errors.New("Invalid TermFerry MCP endpoint")
	}
	return ep, nil
}

func challengeProof(token, role, challenge string) string {
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = io.WriteString(mac, role+"/"+challenge)
	return hex.EncodeToString(mac.Sum(nil)) + "\n"
}

func Authenticate(conn net.Conn, endpoint Endpoint) (*bufio.Reader, error) {
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReaderSize(conn, 4096)
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	challenge := hex.EncodeToString(nonce[:])
	if _, err := fmt.Fprintln(conn, challenge); err != nil {
		return nil, err
	}
	line, err := reader.ReadSlice('\n')
	if err != nil || subtle.ConstantTimeCompare(line, []byte(challengeProof(endpoint.Token, "client", challenge))) != 1 {
		return nil, errors.New("local MCP authentication denied")
	}
	if _, err = io.WriteString(conn, challengeProof(endpoint.Token, "desktop", challenge)); err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return reader, nil
}

// Bridge may close stdin to interrupt a pending read when the desktop disconnects
// or stdout fails. Blocking inputs should implement io.ReadCloser.
func Bridge(dataDir string, stdin io.Reader, stdout io.Writer) error {
	ep, err := readEndpoint(dataDir)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp4", ep.Address, 3*time.Second)
	if err != nil {
		return errors.New("TermFerry desktop MCP is unavailable")
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(conn)
	raw, err := reader.ReadSlice('\n')
	if err != nil || len(raw) != 65 {
		return errors.New("Invalid TermFerry MCP challenge")
	}
	challenge := string(raw[:64])
	if _, err = io.WriteString(conn, challengeProof(ep.Token, "client", challenge)); err != nil {
		return err
	}
	ack, err := reader.ReadSlice('\n')
	if err != nil || subtle.ConstantTimeCompare(ack, []byte(challengeProof(ep.Token, "desktop", challenge))) != 1 {
		return errors.New("TermFerry MCP authentication failed")
	}
	_ = conn.SetDeadline(time.Time{})
	inputDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(conn, stdin)
		if err == nil {
			// Signal EOF to Serve without discarding its final responses.
			err = conn.(*net.TCPConn).CloseWrite()
		}
		if err == nil {
			err = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		}
		// Publish the cause before interrupting the read on failure.
		inputDone <- err
		if err != nil {
			_ = conn.Close()
		}
	}()
	_, outputErr := io.Copy(stdout, reader)
	select {
	case inputErr := <-inputDone:
		if inputErr != nil {
			return inputErr
		}
	default:
		if closer, ok := stdin.(io.Closer); ok {
			_ = closer.Close()
		}
	}
	return outputErr
}

func atomicWrite(path string, data []byte, mode os.FileMode, private bool) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".termferry-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = file.Chmod(mode)
	if err == nil && private {
		err = protectRuntimeFile(file)
	}
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}
