package service

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"termferry/internal/model"
	"termferry/internal/sshx"
)

func (s *Service) validateInspection(rule *InspectionRule) error {
	if rule.IntervalMinutes < 1 || rule.IntervalMinutes > 1440 || len(rule.Target) > 1024 {
		return errors.New("无效的巡检间隔或目标")
	}
	bounded := func(minimum, maximum float64) bool {
		return rule.Threshold >= minimum && rule.Threshold <= maximum
	}
	switch rule.Kind {
	case "disk", "growth", "container":
		if _, err := s.servers.Get(rule.ServerID); err != nil {
			return errors.New("请选择已保存的服务器")
		}
		switch rule.Kind {
		case "disk":
			if strings.HasPrefix(rule.Target, "/") && bounded(1, 100) {
				return nil
			}
		case "growth":
			if (rule.Target == "memory" || strings.HasPrefix(rule.Target, "/")) && bounded(1, 1000) {
				return nil
			}
		case "container":
			if dockerContainerID.MatchString(rule.Target) && bounded(1, 1000) {
				return nil
			}
		}
	case "certificate", "latency":
		target, err := url.Parse(rule.Target)
		if rule.ServerID == "" && err == nil && target.Hostname() != "" && target.User == nil &&
			target.Fragment == "" && target.RawQuery == "" && target.Scheme == "https" {
			if rule.Kind == "certificate" && bounded(1, 365) {
				rule.Target = "https://" + target.Host
				return nil
			}
			if rule.Kind == "latency" && bounded(1, 8000) {
				return nil
			}
		}
	case "database", "backup":
		if rule.Target != "" && rule.Threshold == 0 {
			profile, err := s.databaseProfile(rule.ServerID, rule.Target)
			if err == nil && profile.ID == rule.Target {
				return nil
			}
		}
	}
	return errors.New("巡检类型、目标或阈值无效")
}

func inspectionValue(value float64, detail string) InspectionSample {
	return InspectionSample{Value: &value, Detail: detail}
}

func inspectionUnavailable(status, detail string) InspectionSample {
	return InspectionSample{Status: status, Detail: detail}
}

func (s *Service) sampleInspection(ctx context.Context, rule InspectionRule) InspectionSample {
	switch rule.Kind {
	case "certificate", "latency":
		return sampleInspectionHTTPS(ctx, rule)
	case "backup":
		return s.sampleInspectionBackup(rule)
	case "database":
		return s.sampleInspectionDatabase(ctx, rule)
	}
	conn, identity, err := s.openInspectionSSH(ctx, rule.ServerID)
	if err != nil {
		return inspectionUnavailable("offline", "ssh_unavailable")
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if rule.Kind == "container" {
		sample := sampleInspectionContainer(ctx, conn, rule.Target)
		sample.identity = identity
		return sample
	}
	sample, err := readMonitorSample(conn)
	if err != nil || sample.CollectedAt == nil {
		return inspectionUnavailable("no_data", "host_metrics_unavailable")
	}
	if rule.Kind == "growth" && rule.Target == "memory" {
		if !sample.memoryComplete {
			return inspectionUnavailable("no_data", "host_metrics_unavailable")
		}
		return inspectionValue(float64(sample.MemoryUsed), "memory_bytes")
	}
	for _, disk := range sample.Disks {
		if disk.Mount != rule.Target || disk.Total == 0 {
			continue
		}
		if rule.Kind == "growth" {
			if disk.Available > disk.Total || disk.Used > disk.Total {
				break
			}
			return inspectionValue(float64(disk.Used), "disk_bytes")
		}
		return inspectionValue(float64(disk.UsedPercent), "disk_percent")
	}
	return inspectionUnavailable("no_data", "mount_unavailable")
}

func sampleInspectionHTTPS(ctx context.Context, rule InspectionRule) InspectionSample {
	target, err := url.Parse(rule.Target)
	if err != nil {
		return inspectionUnavailable("no_data", "invalid_target")
	}
	if rule.Kind == "certificate" {
		port := target.Port()
		if port == "" {
			port = "443"
		}
		// Inspect the presented leaf even after expiry. This probe sends no HTTP request.
		dialer := tls.Dialer{Config: &tls.Config{ServerName: target.Hostname(), MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}}
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(target.Hostname(), port))
		if err != nil {
			return inspectionUnavailable("offline", "tls_unavailable")
		}
		defer conn.Close()
		certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
		if len(certs) == 0 || certs[0].VerifyHostname(target.Hostname()) != nil {
			return inspectionUnavailable("no_data", "certificate_unavailable")
		}
		return inspectionValue(time.Until(certs[0].NotAfter).Hours()/24, "certificate_days")
	}
	return sampleInspectionLatency(ctx, rule.Target, &http.Transport{DisableKeepAlives: true})
}

func sampleInspectionLatency(ctx context.Context, target string, transport http.RoundTripper) InspectionSample {
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
	if err != nil {
		return inspectionUnavailable("no_data", "invalid_target")
	}
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	start := time.Now()
	response, err := client.Do(request)
	if err != nil {
		return inspectionUnavailable("offline", "https_unavailable")
	}
	defer response.Body.Close()
	result := inspectionValue(float64(time.Since(start).Microseconds())/1000, "latency_ms")
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		result.Status = "alarm"
		result.Detail = fmt.Sprintf("http_status_%d", response.StatusCode)
	}
	return result
}

func (s *Service) sampleInspectionBackup(rule InspectionRule) InspectionSample {
	if _, err := s.databaseProfile(rule.ServerID, rule.Target); err != nil {
		return inspectionUnavailable("no_data", "profile_unavailable")
	}
	jobs, err := s.ListDatabaseBackupJobs()
	if err != nil {
		return inspectionUnavailable("no_data", "backup_history_unavailable")
	}
	var latest DatabaseBackupJob
	for _, job := range jobs {
		if job.ProfileID != rule.Target || job.Kind != "backup" || !job.StartedAt.After(latest.StartedAt) {
			continue
		}
		latest = job
	}
	switch latest.Status {
	case "succeeded":
		return inspectionUnavailable("healthy", "backup_succeeded")
	case "failed", "missed", "canceled":
		return inspectionUnavailable("alarm", "backup_"+latest.Status)
	}
	return inspectionUnavailable("no_data", "backup_history_unavailable")
}

func (s *Service) sampleInspectionDatabase(ctx context.Context, rule InspectionRule) InspectionSample {
	profile, err := s.databaseProfile(rule.ServerID, rule.Target)
	if err != nil {
		return inspectionUnavailable("no_data", "profile_unavailable")
	}
	password, err := s.databasePassword(ctx, profile, "")
	if err != nil {
		return inspectionUnavailable("no_data", "database_credentials_unavailable")
	}
	ws := &workspace{serverID: profile.ServerID}
	if profile.ServerID != "" {
		conn, _, err := s.openInspectionSSH(ctx, profile.ServerID)
		if err != nil {
			return inspectionUnavailable("offline", "ssh_unavailable")
		}
		defer conn.Close()
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()
		ws.conn = conn
	}
	pool, err := s.newDatabasePool(ctx, "", ws, profile, password)
	if err != nil {
		return inspectionUnavailable("no_data", "database_probe_unavailable")
	}
	defer pool.Close()
	if profile.Engine == DatabaseSQLite {
		var tables int
		err = pool.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&tables)
	} else {
		err = pool.PingContext(ctx)
	}
	if err != nil {
		return inspectionUnavailable("alarm", "database_connection_failed")
	}
	return inspectionUnavailable("healthy", "database_connected")
}

func (s *Service) inspectionSSHTarget(id string) (*model.Server, sshx.Target, string, error) {
	server, err := s.servers.Get(id)
	if err != nil {
		return nil, sshx.Target{}, "", err
	}
	server, err = s.loginServer(server, "", "")
	if err != nil {
		return nil, sshx.Target{}, "", err
	}
	server.Connection.TimeoutMS = 5000
	trusted := func(target sshx.Target, fingerprint string) string {
		if fingerprint != "" {
			return fingerprint
		}
		return s.settings.Get("ssh-host-key:"+net.JoinHostPort(target.Host, strconv.Itoa(target.Port)), "")
	}
	target, err := s.connectionTarget(server, nil)
	if err != nil {
		return nil, target, "", err
	}
	server.HostKeyFingerprint = trusted(target, server.HostKeyFingerprint)
	if server.HostKeyFingerprint == "" {
		return nil, target, "", sshx.ErrHostKeyUntrusted
	}
	identity := []string{target.Host, strconv.Itoa(target.Port), target.User, server.HostKeyFingerprint}
	if target.Route != nil {
		for i := range target.Route.Hops {
			hop := &target.Route.Hops[i]
			hop.Options.ExpectedHostKey = trusted(hop.Target, hop.Options.ExpectedHostKey)
			if hop.Options.ExpectedHostKey == "" {
				return nil, target, "", sshx.ErrHostKeyUntrusted
			}
			identity = append(identity, hop.Target.Host, strconv.Itoa(hop.Target.Port), hop.Target.User, hop.Options.ExpectedHostKey)
		}
	}
	return server, target, fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(identity, "\x00")))), nil
}

func (s *Service) openInspectionSSH(ctx context.Context, id string) (*ssh.Client, string, error) {
	server, target, identity, err := s.inspectionSSHTarget(id)
	if err != nil {
		return nil, "", err
	}
	conn, _, _, err := s.dialWorkspaceTarget(ctx, server, target, "", nil, sshx.Options{})
	return conn, identity, err
}

var errInspectionStateChanged = errors.New("container no longer exited")

func (s *Service) prepareInspectionStart(ctx context.Context, rule InspectionRule) (inspectionStart, error) {
	if rule.Kind != "container" || !dockerContainerID.MatchString(rule.Target) {
		return inspectionStart{}, errors.New("invalid container target")
	}
	conn, identity, err := s.openInspectionSSH(ctx, rule.ServerID)
	if err != nil {
		return inspectionStart{}, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	probe := sampleInspectionContainer(ctx, conn, rule.Target)
	stop()
	if probe.Status != "stopped" {
		_ = conn.Close()
		if probe.Value != nil {
			return inspectionStart{}, errInspectionStateChanged
		}
		return inspectionStart{}, errors.New("container preflight unavailable")
	}
	return inspectionStart{
		identity: identity,
		close:    func() { _ = conn.Close() },
		start: func(ctx context.Context) error {
			return startInspectionContainer(ctx, conn, rule.Target)
		},
		retest: func(ctx context.Context) InspectionSample {
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stop()
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				sample := sampleInspectionContainer(ctx, conn, rule.Target)
				sample.identity = identity
				if sample.Detail != "container_health_starting" {
					return sample
				}
				select {
				case <-ctx.Done():
					return inspectionUnavailable("no_data", "container_unavailable")
				case <-ticker.C:
				}
			}
		},
	}, nil
}

func startInspectionContainer(ctx context.Context, conn *ssh.Client, id string) error {
	if !dockerContainerID.MatchString(id) {
		return errors.New("invalid container target")
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	session, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	// Opening the SSH session can consume the authorization window.
	if err := ctx.Err(); err != nil {
		return err
	}
	return session.Run("docker container start -- " + id)
}

func sampleInspectionContainer(ctx context.Context, conn *ssh.Client, id string) InspectionSample {
	if !dockerContainerID.MatchString(id) {
		return inspectionUnavailable("no_data", "invalid_target")
	}
	const marker = "TERMFERRY_INSPECTION_CONTAINER\n"
	const format = `{"id":{{json .Id}},"state":{{json .State.Status}},"health":{{if .State.Health}}{{json .State.Health.Status}}{{else}}""{{end}},"restartCount":{{.RestartCount}},"startedAt":{{json .State.StartedAt}}}`
	output, err := readDockerOutput(ctx, conn, "printf '\\n%s\\n' TERMFERRY_INSPECTION_CONTAINER; docker container inspect --format "+quoteUserCommand(format)+" -- "+id, 4096)
	if err != nil || output.Truncated {
		return inspectionUnavailable("no_data", "container_unavailable")
	}
	_, raw, found := strings.Cut(output.Text, marker)
	var data struct {
		ID           string
		State        string
		Health       string
		RestartCount *int
		StartedAt    time.Time
	}
	if !found || json.Unmarshal([]byte(raw), &data) != nil || data.ID != id || data.RestartCount == nil || *data.RestartCount < 0 {
		return inspectionUnavailable("no_data", "container_unavailable")
	}
	sample := inspectionValue(float64(*data.RestartCount), "container_running")
	sample.Started = data.StartedAt
	switch {
	case data.State == "exited":
		sample.Status, sample.Detail = "stopped", "container_exited"
	case data.State != "running":
		sample.Status, sample.Detail = "alarm", "container_not_running"
	case data.Health == "starting":
		sample.Status, sample.Detail = "watching", "container_health_starting"
	case data.Health != "" && data.Health != "healthy":
		sample.Status, sample.Detail = "alarm", "container_unhealthy"
	}
	return sample
}
