package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	diagnosticHostTool = "ssh.diagnose"
	diagnosticDiskTool = "disk.scan"
	diagnosticMarker   = "TERMFERRY_DIAGNOSTIC"
)

type diagnosticWindow struct {
	From  time.Time `json:"from"`
	Until time.Time `json:"until"`
}

type diagnosticArguments struct {
	Inodes      bool              `json:"inodes,omitempty"`
	ContainerID string            `json:"containerId"`
	Window      *diagnosticWindow `json:"window"`
	Offset      int               `json:"offset"`
	Limit       int               `json:"limit"`
}

func validateDiagnosticArguments(p diagnosticArguments) error {
	if p.Offset < 0 || p.Offset > 10000 || p.Limit < 0 || p.Limit > 100 {
		return errors.New("invalid container page")
	}
	if p.ContainerID != "" && !dockerContainerID.MatchString(p.ContainerID) {
		return errors.New("invalid container ID")
	}
	if p.Window != nil {
		now := time.Now()
		if p.ContainerID == "" || !p.Window.From.Before(p.Window.Until) ||
			p.Window.From.Before(now.Add(-7*24*time.Hour)) || p.Window.Until.After(now) {
			return errors.New("expected a container ID and a window within the last seven days")
		}
	}
	return nil
}

type diagnosticEvidence struct {
	Source        string            `json:"source"`
	Time          time.Time         `json:"time"`
	Zone          string            `json:"zone"`
	Window        *diagnosticWindow `json:"window,omitempty"`
	Missing       []string          `json:"missing"`
	Truncated     bool              `json:"truncated"`
	Data          any               `json:"data,omitempty"`
	ObservedFrom  *time.Time        `json:"observedFrom,omitempty"`
	ObservedUntil *time.Time        `json:"observedUntil,omitempty"`
}

func newDiagnosticEvidence(source string, window *diagnosticWindow) diagnosticEvidence {
	return diagnosticEvidence{Source: source, Time: time.Now().UTC(), Zone: "UTC", Window: window, Missing: []string{}}
}

func (s *Service) registerDiagnostics() error {
	if err := registerTool(s, diagnosticHostTool, ToolWorkspaceResource, 0, validateDiagnosticArguments, s.diagnoseSSH); err != nil {
		return err
	}
	return registerTool(s, diagnosticDiskTool, ToolDirectoryResource, 0, func(struct{}) error { return nil }, s.scanDiagnosticDisk)
}

// The caller can run separate authorized calls concurrently. Each call keeps
// its own source and failure metadata.
func (s *Service) diagnoseSSH(ctx context.Context, target ToolTarget, args diagnosticArguments) (ToolOutput, error) {
	conn := target.workspace.conn
	sections := map[string]diagnosticEvidence{}
	check := newDiagnosticEvidence("SSH session", nil)
	_, _, err := s.runDiagnostic(ctx, conn, "true", 4096)
	check.Time = time.Now().UTC()
	check.Data = map[string]bool{"reachable": err == nil}
	if err != nil {
		check.Missing = append(check.Missing, "SSH session: "+err.Error())
	}
	sections["connection"] = check

	type probe struct {
		key, source, command string
		limit                int
		window               *diagnosticWindow
		decode               func([]byte, *diagnosticEvidence) error
	}
	host := probe{"host", "Linux /proc and df", monitorCommand, 128 << 10, nil, decodeDiagnosticMonitor}
	inventory := probe{"containers", "Docker ps", dockerContainerListCommand, 512 << 10, nil,
		func(raw []byte, evidence *diagnosticEvidence) error {
			return decodeDiagnosticContainers(raw, evidence, args)
		}}
	probes := []probe{host, inventory}
	// Quick checks only need their named probes. A general diagnosis still
	// collects inventory and trends for correlation.
	quick, _ := ctx.Value(quickCheckKey{}).(string)
	switch quick {
	case "host", "disk":
		probes = []probe{host}
	case "container":
		probes = nil
	}
	if args.Inodes {
		probes = append(probes, probe{"inodes", "Linux df -Pi", inodeCommand, 128 << 10, nil, decodeInodes})
	}
	if args.ContainerID != "" {
		probes = append(probes, probe{"container", "Docker inspect", diagnosticInspectCommand(args.ContainerID), 8 << 10, nil, decodeDiagnosticInspect})
	}
	if args.Window != nil {
		probes = append(probes, probe{"logs", "Docker logs", diagnosticLogsCommand(args), 128 << 10, args.Window, decodeDiagnosticLogs})
		if quick != "container" {
			probes = append(probes, probe{"trend", "TermFerry container collector", diagnosticTrendCommand(args), 512 << 10, args.Window, decodeDiagnosticTrend})
		}
	}
	if len(check.Missing) > 0 {
		for _, item := range probes {
			evidence := newDiagnosticEvidence(item.source, item.window)
			evidence.Missing = append(evidence.Missing, "entire scope: SSH session unavailable")
			sections[item.key] = evidence
		}
		return ToolOutput{Content: sections, Retryable: true}, err
	}

	for _, item := range probes {
		evidence := newDiagnosticEvidence(item.source, item.window)
		start := time.Now().UTC()
		raw, clipped, runErr := s.runDiagnostic(ctx, conn, item.command, item.limit)
		evidence.Time = time.Now().UTC()
		finish := evidence.Time
		evidence.Truncated = clipped
		if runErr == nil {
			runErr = item.decode(raw, &evidence)
			if item.key == "host" {
				evidence.ObservedFrom, evidence.ObservedUntil = &start, &finish
			}
		} else if item.key == "logs" && errors.Is(runErr, context.DeadlineExceeded) && len(raw) > 0 {
			evidence.Truncated = true
			_ = item.decode(raw, &evidence)
			evidence.Missing = append(evidence.Missing, "SSH log read exceeded its deadline")
			runErr = nil
		}
		if runErr != nil {
			evidence.Missing = append(evidence.Missing, "entire scope: "+runErr.Error())
		}
		sections[item.key] = evidence
	}
	var truncated bool
	for _, evidence := range sections {
		truncated = truncated || evidence.Truncated
	}
	return ToolOutput{Content: sections, Truncated: truncated}, nil
}

func decodeDiagnosticMonitor(raw []byte, evidence *diagnosticEvidence) error {
	sample := parseMonitor(string(raw))
	if sample.CollectedAt != nil {
		evidence.Time = *sample.CollectedAt
	} else {
		evidence.Missing = append(evidence.Missing, "remote sample timestamp")
	}
	if sample.Zone != "" {
		evidence.Zone = sample.Zone
	} else {
		evidence.Missing = append(evidence.Missing, "host time zone")
	}
	if len(sample.CPUs) == 0 {
		evidence.Missing = append(evidence.Missing, "CPU counters")
	}
	if sample.MemoryTotal == 0 {
		evidence.Missing = append(evidence.Missing, "memory")
	}
	if len(sample.Network) == 0 {
		evidence.Missing = append(evidence.Missing, "non-loopback network counters")
	}
	if len(sample.Disks) == 0 || sample.DiskIncomplete || evidence.Truncated {
		evidence.Missing = append(evidence.Missing, "local filesystem capacity")
	}
	if len(sample.LoadAverage) != 3 {
		evidence.Missing = append(evidence.Missing, "load average")
	}
	evidence.Data = sample
	return nil
}

func diagnosticPayload(raw []byte, marker string, truncated bool) ([]byte, error) {
	_, payload, found := bytes.Cut(raw, []byte(marker))
	if !found {
		return nil, errors.New("missing response marker")
	}
	if truncated {
		end := bytes.LastIndexByte(payload, '\n')
		if end < 0 {
			return nil, errors.New("response exceeds byte limit")
		}
		payload = payload[:end+1]
	}
	return payload, nil
}

// Keep the prefix so missing ranges can be reported after the last complete
// record. A separate per-service limit bounds outstanding SSH channels,
// including peers that stop answering channel-open messages.
func (s *Service) runDiagnostic(ctx context.Context, conn *ssh.Client, command string, limit int) ([]byte, bool, error) {
	return s.runDiagnosticInput(ctx, conn, command, limit, nil, 8*time.Second)
}

func (s *Service) runDiagnosticInput(ctx context.Context, conn *ssh.Client, command string, limit int, input io.Reader, timeout time.Duration) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if conn == nil {
		return nil, false, errors.New("SSH connection unavailable")
	}
	select {
	case s.diagnosticSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}

	output := &diagnosticBuffer{limit: limit}
	done := make(chan error, 1)
	go func() {
		defer func() { <-s.diagnosticSlots }()
		session, err := conn.NewSession()
		if err != nil {
			done <- err
			return
		}
		defer session.Close()
		if err := ctx.Err(); err != nil {
			done <- err
			return
		}
		stop := context.AfterFunc(ctx, func() {
			_ = session.Signal(ssh.SIGTERM)
			_ = session.Close()
		})
		defer stop()
		session.Stdout = output
		session.Stdin = input
		stderr := &diagnosticBuffer{limit: 2048}
		session.Stderr = stderr
		err = session.Run("printf '\\n%s\\n' " + diagnosticMarker + "; " + command)
		if err != nil {
			if detail := strings.TrimSpace(string(stderr.data)); detail != "" {
				err = fmt.Errorf("%w: %s", err, detail)
			}
		}
		done <- err
	}()

	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}

	output.mu.Lock()
	defer output.mu.Unlock()
	_, payload, found := bytes.Cut(output.data, []byte(diagnosticMarker+"\n"))
	if !found && err == nil {
		err = errors.New("missing SSH response marker")
	}
	return bytes.Clone(payload), output.truncated, err
}

type diagnosticBuffer struct {
	mu        sync.Mutex
	data      []byte
	limit     int
	truncated bool
}

func (b *diagnosticBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	size := min(len(p), b.limit-len(b.data))
	b.data = append(b.data, p[:size]...)
	b.truncated = b.truncated || size < len(p)
	return len(p), nil
}

func decodeDiagnosticContainers(raw []byte, evidence *diagnosticEvidence, args diagnosticArguments) error {
	payload, err := diagnosticPayload(raw, dockerListMarker, evidence.Truncated)
	if err != nil {
		return err
	}
	containers, err := parseDockerContainers(string(payload))
	if err != nil {
		return err
	}
	start := min(args.Offset, len(containers))
	limit := args.Limit
	if limit == 0 {
		limit = 50
	}
	end := min(start+limit, len(containers))
	page := struct {
		Containers []DockerContainer `json:"containers"`
		NextOffset *int              `json:"nextOffset,omitempty"`
	}{Containers: containers[start:end]}
	if end < len(containers) && end <= 10000 {
		page.NextOffset = &end
	}
	if end < len(containers) {
		evidence.Missing = append(evidence.Missing, fmt.Sprintf("container offsets %d onward", end))
	}
	if evidence.Truncated {
		evidence.Missing = append(evidence.Missing, fmt.Sprintf("container offsets %d onward exceed byte limit", len(containers)))
	}
	evidence.Data = page
	return nil
}

func diagnosticInspectCommand(containerID string) string {
	const format = `{"state":{{json .State.Status}},"startedAt":{{json .State.StartedAt}},"restartCount":{{.RestartCount}}}`
	return "docker container inspect --format " + quoteUserCommand(format) + " -- " + containerID
}

func decodeDiagnosticInspect(raw []byte, evidence *diagnosticEvidence) error {
	var state struct {
		State        string    `json:"state"`
		StartedAt    time.Time `json:"startedAt"`
		RestartCount int       `json:"restartCount"`
	}
	if evidence.Truncated {
		return errors.New("container state exceeds byte limit")
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	evidence.Data = state
	return nil
}

func diagnosticLogsCommand(args diagnosticArguments) string {
	since := quoteUserCommand(args.Window.From.UTC().Format(time.RFC3339Nano))
	until := quoteUserCommand(args.Window.Until.UTC().Format(time.RFC3339Nano))
	return "docker logs --timestamps --since " + since + " --until " + until + " -- " + args.ContainerID + " 2>&1"
}

func decodeDiagnosticLogs(raw []byte, evidence *diagnosticEvidence) error {
	if evidence.Truncated {
		end := bytes.LastIndexByte(raw, '\n')
		raw = raw[:max(0, end+1)]
		last := evidence.Window.From
		for _, line := range strings.Split(string(raw), "\n") {
			stamp, _, _ := strings.Cut(line, " ")
			if observed, err := time.Parse(time.RFC3339Nano, stamp); err == nil && observed.After(last) {
				last = observed.UTC()
			}
		}
		evidence.Missing = append(evidence.Missing, fmt.Sprintf("log byte limit reached, coverage from %s to %s uncertain", last.Format(time.RFC3339Nano), evidence.Window.Until.UTC().Format(time.RFC3339Nano)))
	}
	evidence.Data = strings.ToValidUTF8(string(raw), "�")
	return nil
}

func diagnosticTrendCommand(args diagnosticArguments) string {
	// Older collectors accept a relative duration. Compute it against the
	// remote clock and then filter their original timestamps to the window.
	return "now=$(date +%s) || exit 1\n" +
		"minutes=$(( (now - " + strconv.FormatInt(args.Window.From.Unix(), 10) + ") / 60 + 2 ))\n" +
		"[ \"$minutes\" -ge 1 ] && [ \"$minutes\" -le 525600 ] || exit 1\n" +
		collectorHistoryInvocation(args.ContainerID, `"$minutes"`)
}

func decodeDiagnosticTrend(raw []byte, evidence *diagnosticEvidence) error {
	payload, err := diagnosticPayload(raw, collectorMarker, evidence.Truncated)
	if err != nil {
		return err
	}
	var samples []ContainerSample
	if err := json.Unmarshal(payload, &samples); err != nil {
		return err
	}
	points := make([]ContainerSample, 0, len(samples))
	previous := evidence.Window.From
	for _, sample := range samples {
		at := time.UnixMilli(sample.Time).UTC()
		if at.Before(evidence.Window.From) || at.After(evidence.Window.Until) {
			continue
		}
		if at.Sub(previous) > time.Hour {
			evidence.Missing = append(evidence.Missing, previous.UTC().Format(time.RFC3339Nano)+" to "+at.Format(time.RFC3339Nano)+" has no returned samples")
		}
		points = append(points, sample)
		previous = at
	}
	if len(points) == 0 {
		evidence.Missing = append(evidence.Missing, "entire window: no stored samples")
	} else if previous.Before(evidence.Window.Until) {
		evidence.Missing = append(evidence.Missing, previous.Format(time.RFC3339Nano)+" to "+evidence.Window.Until.UTC().Format(time.RFC3339Nano)+" has no returned samples")
	}
	if len(points) > 0 {
		first := time.UnixMilli(points[0].Time).UTC()
		if first.After(evidence.Window.From) && first.Sub(evidence.Window.From) <= time.Hour {
			evidence.Missing = append(evidence.Missing, evidence.Window.From.UTC().Format(time.RFC3339Nano)+" to "+first.Format(time.RFC3339Nano)+" has no returned samples")
		}
	}
	evidence.Data = points
	return nil
}
