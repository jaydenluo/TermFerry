package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"termferry/internal/service"
)

// The listeners and upstream connections belong to a separate SSH session so
// the fixture survives the interruption of the application's workspace.
func startDorisRecoveryProxy(t *testing.T, fixture *ssh.Client, upstream string, modify func(*http.Response) error) string {
	t.Helper()
	upstreamURL, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := fixture.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) {
		req.SetURL(upstreamURL)
		// Let the upstream HTTP transport decode the BE reply before inspection.
		req.Out.Header.Del("Accept-Encoding")
	}}
	transport := &http.Transport{
		DialContext:           fixture.DialContext,
		DisableKeepAlives:     true,
		ExpectContinueTimeout: 5 * time.Second,
		ResponseHeaderTimeout: 25 * time.Second,
	}
	proxy.Transport, proxy.ModifyResponse = transport, modify
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		transport.CloseIdleConnections()
	})
	return listener.Addr().String()
}

func TestDatabaseDorisRecoversAfterCommittedResponseLoss(t *testing.T) {
	host := os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_HOST")
	if host == "" {
		t.Skip("run the Doris fixture to enable this integration test")
	}
	directory := t.TempDir()
	svc, err := service.New(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	keyPath := os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY")
	ws := openDatabaseFixture(t, svc, keyPath)
	privateKey, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := ssh.Dial("tcp", net.JoinHostPort(ws.Host, strconv.Itoa(ws.Port)), &ssh.ClientConfig{
		User: ws.User,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if fingerprint := ssh.FingerprintSHA256(key); fingerprint != ws.HostKey {
				return fmt.Errorf("fixture host key changed: %s", fingerprint)
			}
			return nil
		},
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fixture.Close() })

	var backendRequests, frontendWrites atomic.Int32
	var blockLookup atomic.Bool
	committedLabels := make(chan string, 1)
	backend := startDorisRecoveryProxy(t, fixture, os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_BACKEND_URL"), func(response *http.Response) error {
		if backendRequests.Add(1) == 1 {
			// Only change the acknowledgement after a real commit. A timeout
			// must cause label reconciliation, never another aggregate write.
			defer response.Body.Close()
			var first map[string]json.RawMessage
			if err := json.NewDecoder(response.Body).Decode(&first); err != nil {
				return err
			}
			if string(first["Status"]) != `"Success"` {
				return fmt.Errorf("first shard rejected: %s", first["Status"])
			}
			first["Status"] = json.RawMessage(`"Publish Timeout"`)
			body, err := json.Marshal(first)
			if err != nil {
				return err
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			response.ContentLength = int64(len(body))
			response.Header.Set("Content-Length", strconv.Itoa(len(body)))
			return nil
		}
		if backendRequests.Load() != 2 {
			return errors.New("fixture received an unexpected third Stream Load request")
		}
		defer response.Body.Close()
		var reply struct {
			Status           string `json:"Status"`
			NumberLoadedRows int    `json:"NumberLoadedRows"`
		}
		if err := json.NewDecoder(response.Body).Decode(&reply); err != nil {
			return err
		}
		if response.StatusCode != http.StatusOK || reply.Status != "Success" || reply.NumberLoadedRows != 2 {
			return fmt.Errorf("Doris did not accept the batch: HTTP %d, %+v", response.StatusCode, reply)
		}
		committedLabels <- response.Request.Header.Get("label")
		if err := svc.CloseWorkspace(ws.WorkspaceID); err != nil {
			return err
		}
		return errors.New("fixture dropped Doris's successful Stream Load response")
	})
	front := startDorisRecoveryProxy(t, fixture, os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_HTTP_URL"), func(response *http.Response) error {
		if response.Request.Method == http.MethodGet && blockLookup.Load() {
			return errors.New("fixture interrupted label lookup")
		}
		if response.Request.Method != http.MethodGet {
			frontendWrites.Add(1)
		}
		if response.StatusCode != http.StatusTemporaryRedirect {
			return nil
		}
		redirect, err := response.Location()
		if err != nil {
			return err
		}
		redirect.Host = backend
		response.Header.Set("Location", redirect.String())
		return nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, service.DatabaseConnectionInput{Profile: service.DatabaseProfile{
		Name: "Doris response loss fixture", Engine: service.DatabaseDoris, Transport: "tcp", Host: host,
		Username: "root", DorisHTTPURL: "http://" + front, DorisBackendURLs: "http://" + backend,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, ""); err != nil {
		t.Fatal(err)
	}
	database, lifetime, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		"CREATE DATABASE termferry_response_loss",
		"CREATE TABLE termferry_response_loss.payments (id BIGINT NOT NULL, amount BIGINT SUM) ENGINE=OLAP AGGREGATE KEY(id) DISTRIBUTED BY HASH(id) BUCKETS 1 PROPERTIES ('replication_num'='1')",
	} {
		if _, err := database.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	input := service.DorisStreamLoadInput{
		Database: "termferry_response_loss", Table: "payments", BatchID: "acknowledgement-lost",
		Columns: []string{"id", "amount"}, Rows: []map[string]any{{"id": 1, "amount": 10}, {"id": 1, "amount": 21}},
	}
	prefix := make([]map[string]any, 50000)
	for i := range prefix {
		prefix[i] = map[string]any{"id": 1, "amount": 1}
	}
	input.Rows = append(prefix, input.Rows...)
	lost, err := svc.ApplyDorisStreamLoad(ctx, ws.WorkspaceID, profile.ID, input)
	if err == nil || len(lost.Shards) != 2 || lost.Shards[0].State != "VISIBLE" || lost.Shards[1].State != "UNKNOWN" || lost.State != "UNKNOWN" || lost.Label == "" || lost.Status != "" || lifetime.Err() == nil {
		t.Fatalf("expected lost acknowledgement and closed SSH workspace: %+v %v", lost, err)
	}
	select {
	case label := <-committedLabels:
		if label != lost.Label {
			t.Fatalf("BE committed label %q, application recorded %q", label, lost.Label)
		}
	default:
		t.Fatal("fixture did not observe a successful Doris commit")
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := service.New(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	reconnected, err := restarted.OpenWorkspaceSession(ws.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.CloseWorkspace(reconnected.WorkspaceID)
	if _, err := restarted.OpenDatabaseConnection(ctx, reconnected.WorkspaceID, profile.ID, ""); err != nil {
		t.Fatal(err)
	}
	blockLookup.Store(true)
	blocked, lookupErr := restarted.ApplyDorisStreamLoad(ctx, reconnected.WorkspaceID, profile.ID, input)
	blockLookup.Store(false)
	if lookupErr == nil || blocked.State != "UNKNOWN" || frontendWrites.Load() != 2 || backendRequests.Load() != 2 {
		t.Fatalf("replay during unavailable lookup: %+v %v", blocked, lookupErr)
	}
	state, err := restarted.GetDorisLoadState(ctx, reconnected.WorkspaceID, profile.ID, input.Database, lost.Label)
	if err != nil || state != "VISIBLE" {
		t.Fatalf("state of committed batch after reconnect: %s %v", state, err)
	}
	verify := input
	verify.VerifyOnly = true
	checked, err := restarted.ApplyDorisStreamLoad(ctx, reconnected.WorkspaceID, profile.ID, verify)
	if err != nil || checked.State != "VISIBLE" || checked.Label != lost.Label || checked.Digest != lost.Digest {
		t.Fatalf("verify original batch: %+v, error=%v", checked, err)
	}
	if frontCount, backCount := frontendWrites.Load(), backendRequests.Load(); frontCount != 2 || backCount != 2 {
		t.Fatalf("status and verification must not submit another Stream Load, FE writes=%d BE requests=%d", frontCount, backCount)
	}
	replayed, err := restarted.ApplyDorisStreamLoad(ctx, reconnected.WorkspaceID, profile.ID, input)
	if err != nil || replayed.State != "VISIBLE" || replayed.Disposition != "already-visible" || replayed.Label != lost.Label || backendRequests.Load() != 2 {
		t.Fatalf("replay after reconnect: %+v, BE requests=%d, error=%v", replayed, backendRequests.Load(), err)
	}
	database, _, _, err = restarted.DatabaseSession(reconnected.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	var count, amount int
	query := "SELECT COUNT(*), SUM(amount) FROM " + input.Database + "." + input.Table
	if err := database.QueryRowContext(ctx, query).Scan(&count, &amount); err != nil || count != 1 || amount != 50031 {
		t.Fatalf("recovered aggregate rows=%d sum=%d: %v", count, amount, err)
	}
	t.Logf("Doris committed %s before SSH closed; reconnect found %s, replay returned %s, BE requests=%d, sum=%d", lost.Label, state, replayed.Disposition, backendRequests.Load(), amount)
}
