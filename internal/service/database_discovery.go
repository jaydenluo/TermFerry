package service

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type DatabaseDiscoveryCandidate struct {
	Profile       DatabaseProfile `json:"profile"`
	Address       string          `json:"address"`
	PortSuggested bool            `json:"portSuggested"`
}

type DatabaseDiscoveryResult struct {
	Candidates []DatabaseDiscoveryCandidate `json:"candidates"`
	Warnings   []string                     `json:"warnings"`
}

type databaseDiscoveryEngine struct {
	engine string
	port   int
}

var databaseDiscoveryPorts = map[int]string{
	3306: DatabaseMySQL, 5432: DatabasePostgres, 1433: DatabaseSQLServer, 1521: DatabaseOracle,
}

var databaseContainerEngines = []struct {
	pattern *regexp.Regexp
	databaseDiscoveryEngine
}{
	{databaseImagePattern("postgres(?:ql)?|postgis|timescaledb"), databaseDiscoveryEngine{DatabasePostgres, 5432}},
	{databaseImagePattern("mariadb"), databaseDiscoveryEngine{DatabaseMariaDB, 3306}},
	{databaseImagePattern("mysql|percona"), databaseDiscoveryEngine{DatabaseMySQL, 3306}},
	{databaseImagePattern("doris(?:-fe)?"), databaseDiscoveryEngine{DatabaseDoris, 9030}},
	{databaseImagePattern("starrocks(?:/allin1-ubuntu|/fe|-fe)?"), databaseDiscoveryEngine{DatabaseStarRocks, 9030}},
	{databaseImagePattern("mssql|sqlserver"), databaseDiscoveryEngine{DatabaseSQLServer, 1433}},
	{databaseImagePattern("clickhouse(?:-server)?"), databaseDiscoveryEngine{DatabaseClickHouse, 8123}},
	{databaseImagePattern("oracle(?:-free|-xe|-database)?|database/free"), databaseDiscoveryEngine{DatabaseOracle, 1521}},
}

func databaseImagePattern(names string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[/_-])(?:` + names + `)(?:$|[/_-])`)
}

func databaseContainerEngine(image string) (databaseDiscoveryEngine, bool) {
	ref, _, _ := strings.Cut(strings.ToLower(image), "@")
	slash := strings.LastIndexByte(ref, '/')
	tag := ""
	if colon := strings.LastIndexByte(ref, ':'); colon > slash {
		ref, tag = ref[:colon], ref[colon+1:]
	}
	if strings.Contains(ref, "/doris") && (strings.HasPrefix(tag, "be-") || strings.HasPrefix(tag, "broker-") ||
		strings.HasSuffix(ref, "doris-be") || strings.HasSuffix(ref, "doris-broker")) {
		return databaseDiscoveryEngine{}, false
	}
	if strings.Contains(ref, "starrocks/") && !strings.Contains(ref, "allin1") &&
		!strings.HasSuffix(ref, "/fe") && !strings.Contains(ref, "starrocks-fe") {
		return databaseDiscoveryEngine{}, false
	}
	for _, family := range databaseContainerEngines {
		if family.pattern.MatchString(ref) {
			return family.databaseDiscoveryEngine, true
		}
	}
	return databaseDiscoveryEngine{}, false
}

func (s *Service) DiscoverDatabases(ctx context.Context, workspaceID string) (DatabaseDiscoveryResult, error) {
	result := DatabaseDiscoveryResult{Candidates: []DatabaseDiscoveryCandidate{}, Warnings: []string{}}
	ws, err := s.getSSHConnection(workspaceID)
	if err != nil {
		return result, err
	}
	hostDone := make(chan DatabaseDiscoveryResult, 1)
	go func() { hostDone <- discoverHostDatabases(ctx, ws) }()
	containers, err := s.ListDockerContainers(ctx, workspaceID)
	if err != nil {
		result.Warnings = append(result.Warnings, "无法读取 Docker 容器，请检查 Docker 是否可用及 SSH 用户权限。")
	} else {
		candidates, incomplete := discoverDockerDatabases(ctx, ws, containers)
		result.Candidates = append(result.Candidates, candidates...)
		if incomplete {
			result.Warnings = append(result.Warnings, "部分 Docker 容器的网络信息无法读取。")
		}
	}
	host := <-hostDone
	result.Candidates = append(result.Candidates, host.Candidates...)
	result.Warnings = append(result.Warnings, host.Warnings...)
	return result, ctx.Err()
}

func discoverHostDatabases(ctx context.Context, ws *workspace) DatabaseDiscoveryResult {
	var result DatabaseDiscoveryResult
	const markerTCP = "TERMFERRY_DATABASE_TCP\n"
	const markerUnix = "TERMFERRY_DATABASE_UNIX\n"
	const command = `command -v ss >/dev/null 2>&1 || exit 1
printf '\n%s\n' TERMFERRY_DATABASE_TCP
ss -H -ltnp || exit 1
printf '\n%s\n' TERMFERRY_DATABASE_UNIX
ss -H -lxnp`
	output, err := readDockerOutput(ctx, ws.conn, command, 1<<20)
	if err != nil || output.Truncated {
		result.Warnings = append(result.Warnings, "无法读取宿主机监听信息，请检查服务器是否提供 ss。")
		return result
	}
	_, listeners, found := strings.Cut(output.Text, markerTCP)
	tcp, sockets, hasSockets := strings.Cut(listeners, markerUnix)
	if !found || !hasSockets {
		result.Warnings = append(result.Warnings, "宿主机监听信息不完整。")
		return result
	}
	seen := map[DatabaseProfile]bool{}
	for _, group := range []struct{ transport, lines string }{{"tcp", tcp}, {"unix", sockets}} {
		for line := range strings.SplitSeq(group.lines, "\n") {
			profile, ok := databaseListenerProfile(group.transport, line)
			if !ok || seen[profile] {
				continue
			}
			seen[profile] = true
			address := profile.SocketPath
			if group.transport == "tcp" {
				address = net.JoinHostPort(profile.Host, strconv.Itoa(profile.Port))
			}
			result.Candidates = append(result.Candidates, DatabaseDiscoveryCandidate{Profile: profile, Address: address})
		}
	}
	return result
}

var databaseListenerProcess = regexp.MustCompile(`\("([^"]+)",pid=`)

func databaseListenerProfile(transport, line string) (DatabaseProfile, bool) {
	fields := strings.Fields(line)
	index := 3
	if transport == "unix" {
		index = 4
		if len(fields) < 5 || fields[0] != "u_str" {
			return DatabaseProfile{}, false
		}
	}
	if len(fields) <= index {
		return DatabaseProfile{}, false
	}
	profile := DatabaseProfile{Transport: transport, TLSMode: "disabled"}
	process := databaseListenerProcess.FindStringSubmatch(line)
	if len(process) > 1 {
		switch process[1] {
		case "mysqld":
			profile.Engine = DatabaseMySQL
		case "mariadbd":
			profile.Engine = DatabaseMariaDB
		case "postgres", "postmaster":
			profile.Engine = DatabasePostgres
		case "sqlservr":
			profile.Engine = DatabaseSQLServer
		case "tnslsnr":
			profile.Engine = DatabaseOracle
		case "clickhouse-serv", "clickhouse":
			profile.Engine = DatabaseClickHouse
		default:
			return DatabaseProfile{}, false
		}
	}
	if transport == "unix" {
		profile.SocketPath = fields[index]
		if !path.IsAbs(profile.SocketPath) {
			return DatabaseProfile{}, false
		}
		name := path.Base(profile.SocketPath)
		switch {
		case strings.HasPrefix(name, ".s.PGSQL."):
			profile.Engine = DatabasePostgres
			profile.Port, _ = strconv.Atoi(strings.TrimPrefix(name, ".s.PGSQL."))
		case name == "mysqld.sock" || name == "mysql.sock" || name == "mariadb.sock":
			if profile.Engine == "" {
				profile.Engine = DatabaseMySQL
			}
			if name == "mariadb.sock" {
				profile.Engine = DatabaseMariaDB
			}
		default:
			return DatabaseProfile{}, false
		}
		profile.Name = profile.Engine + " · " + profile.SocketPath
	} else {
		host, port, err := net.SplitHostPort(fields[index])
		if err != nil {
			return DatabaseProfile{}, false
		}
		profile.Port, _ = strconv.Atoi(port)
		if profile.Port < 1 || profile.Port > 65535 {
			return DatabaseProfile{}, false
		}
		if profile.Engine == "" {
			profile.Engine = databaseDiscoveryPorts[profile.Port]
		}
		if host == "*" || host == "0.0.0.0" {
			host = "127.0.0.1"
		} else if host == "::" {
			host = "::1"
		}
		if _, err := netip.ParseAddr(host); err != nil {
			return DatabaseProfile{}, false
		}
		profile.Host = host
		profile.Name = profile.Engine + " · " + net.JoinHostPort(host, port)
	}
	if profile.Engine == DatabaseSQLServer {
		profile.TLSMode = "verify-full"
	}
	if profile.Engine == DatabaseClickHouse {
		switch profile.Port {
		case 8123:
		case 8443:
			profile.TLSMode = "verify-full"
		default:
			return DatabaseProfile{}, false
		}
	}
	return profile, profile.Engine != ""
}

type databaseDockerDiscoveryInspect struct {
	databaseDockerInspect
	ID      string              `json:"id"`
	Exposed map[string]struct{} `json:"exposed"`
	Hints   map[string]string   `json:"hints"`
}

func discoverDockerDatabases(ctx context.Context, ws *workspace, containers []DockerContainer) ([]DatabaseDiscoveryCandidate, bool) {
	const marker = "TERMFERRY_DATABASE_DISCOVERY\n"
	// The inspect template emits only endpoint metadata and the named account/database hints.
	const fields = `{"id":{{json .Id}},"running":{{json .State.Running}},"mode":{{json .HostConfig.NetworkMode}},"networks":{{json .NetworkSettings.Networks}},"ports":{{json .NetworkSettings.Ports}},"exposed":{{json .Config.ExposedPorts}},"hints":{ {{range .Config.Env}}{{$pair := split . "="}}{{$name := index $pair 0}}{{if or (eq $name "MYSQL_USER" "MYSQL_DATABASE" "MARIADB_USER" "MARIADB_DATABASE" "POSTGRES_USER" "POSTGRES_DB" "CLICKHOUSE_USER" "CLICKHOUSE_DB" "APP_USER" "ORACLE_DATABASE")}}{{json $name}}:{{json (slice . (len (printf "%s=" $name))) }},{{end}}{{end}}"end":""}}`
	byID := make(map[string]DockerContainer)
	engines := make(map[string]databaseDiscoveryEngine)
	var ids []string
	for _, container := range containers {
		if container.State != "running" {
			continue
		}
		if engine, ok := databaseContainerEngine(container.Image); ok {
			ids = append(ids, container.ID)
			byID[container.ID], engines[container.ID] = container, engine
		}
	}
	type inspection struct {
		container DockerContainer
		engine    databaseDiscoveryEngine
		inspect   databaseDockerDiscoveryInspect
	}
	var inspected []inspection
	incomplete := false
	for batch := range slices.Chunk(ids, 48) {
		command := "printf '\\n%s\\n' TERMFERRY_DATABASE_DISCOVERY; docker inspect --type container --format " +
			quoteUserCommand(fields) + " -- " + strings.Join(batch, " ")
		output, err := readDockerOutput(ctx, ws.conn, command, 2<<20)
		_, payload, found := strings.Cut(output.Text, marker)
		if err != nil || !found || output.Truncated {
			incomplete = true
			continue
		}
		for line := range strings.SplitSeq(strings.TrimSpace(payload), "\n") {
			var inspect databaseDockerDiscoveryInspect
			if json.Unmarshal([]byte(line), &inspect) != nil {
				incomplete = true
				continue
			}
			if container, ok := byID[inspect.ID]; ok && inspect.Running && (inspect.Mode == "host" || len(inspect.addresses()) > 0 || len(inspect.Ports) > 0) {
				inspected = append(inspected, inspection{container, engines[inspect.ID], inspect})
			}
		}
	}
	candidates := make([]DatabaseDiscoveryCandidate, len(inspected))
	jobs := make(chan int, len(inspected))
	for i := range inspected {
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(6, len(inspected)) {
		workers.Go(func() {
			for i := range jobs {
				item := inspected[i]
				var listeners map[int]bool
				if ctx.Err() == nil && item.inspect.Mode != "host" && !strings.HasPrefix(item.inspect.Mode, "container:") {
					listeners = databaseContainerListeners(ctx, ws, item.container.ID)
				}
				candidates[i] = databaseDockerCandidate(item.container, item.engine, item.inspect, listeners)
			}
		})
	}
	workers.Wait()
	return candidates, incomplete
}

func databaseContainerListeners(ctx context.Context, ws *workspace, containerID string) map[int]bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	command := "docker exec -- " + containerID + " sh -c 'cat /proc/net/tcp; test ! -r /proc/net/tcp6 || cat /proc/net/tcp6'"
	output, err := readDockerOutput(ctx, ws.conn, command, 64<<10)
	if err != nil || output.Truncated {
		return nil
	}
	ports := make(map[int]bool)
	for line := range strings.SplitSeq(output.Text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[3] != "0A" {
			continue
		}
		address, port, ok := strings.Cut(fields[1], ":")
		if number, err := strconv.ParseUint(port, 16, 16); ok && err == nil && number != 0 && address != "0B00007F" {
			ports[int(number)] = true
		}
	}
	return ports
}

func databaseDockerCandidate(container DockerContainer, engine databaseDiscoveryEngine, inspect databaseDockerDiscoveryInspect, listeners map[int]bool) DatabaseDiscoveryCandidate {
	profile := DatabaseProfile{
		Name: container.Name, Engine: engine.engine, Transport: "docker", Port: engine.port, TLSMode: "disabled",
		ContainerID: container.ID, ContainerName: container.Name, ComposeProject: container.Project, ComposeService: container.Service,
	}
	if profile.ComposeProject == "" || profile.ComposeService == "" {
		profile.ComposeProject, profile.ComposeService = "", ""
	}
	ports := map[int]bool{}
	for key := range inspect.Exposed {
		if number, ok := strings.CutSuffix(key, "/tcp"); ok {
			if port, err := strconv.Atoi(number); err == nil && port > 0 && port <= 65535 {
				ports[port] = true
			}
		}
	}
	for key := range inspect.Ports {
		if number, ok := strings.CutSuffix(key, "/tcp"); ok {
			if port, err := strconv.Atoi(number); err == nil && port > 0 && port <= 65535 {
				ports[port] = true
			}
		}
	}
	if engine.engine == DatabaseMySQL || engine.engine == DatabaseMariaDB {
		delete(listeners, 33060) // MySQL X Protocol uses a different driver.
		delete(ports, 33060)
	}
	if len(listeners) > 0 && (listeners[engine.port] || !ports[engine.port] || engine.engine == DatabaseMySQL || engine.engine == DatabaseMariaDB || engine.engine == DatabasePostgres) {
		ports = listeners
	}
	if engine.engine == DatabaseClickHouse && !ports[engine.port] && ports[8443] {
		profile.Port, profile.TLSMode = 8443, "verify-full"
	} else if !ports[engine.port] && len(ports) == 1 && engine.engine != DatabaseClickHouse && engine.engine != DatabaseStarRocks && engine.engine != DatabaseDoris {
		for port := range ports {
			profile.Port = port
		}
	}
	hints := inspect.Hints
	switch engine.engine {
	case DatabaseMySQL:
		profile.Username, profile.Database = hints["MYSQL_USER"], hints["MYSQL_DATABASE"]
	case DatabaseMariaDB:
		profile.Username = stringDefault(hints["MARIADB_USER"], hints["MYSQL_USER"])
		profile.Database = stringDefault(hints["MARIADB_DATABASE"], hints["MYSQL_DATABASE"])
	case DatabasePostgres:
		profile.Username = stringDefault(hints["POSTGRES_USER"], "postgres")
		profile.Database = stringDefault(hints["POSTGRES_DB"], profile.Username)
	case DatabaseClickHouse:
		profile.Username, profile.Database = stringDefault(hints["CLICKHOUSE_USER"], "default"), hints["CLICKHOUSE_DB"]
	case DatabaseSQLServer:
		profile.TLSMode = "verify-full"
	case DatabaseOracle:
		profile.Username, profile.Database = hints["APP_USER"], hints["ORACLE_DATABASE"]
	}
	var address string
	if networks := inspect.addresses(); len(networks) == 1 {
		profile.DockerNetwork = networks[0].Name
	}
	if host, port, err := dockerDatabaseAddress(inspect.databaseDockerInspect, profile.DockerNetwork, profile.Port); err == nil {
		address = net.JoinHostPort(host, strconv.Itoa(port))
	}
	if profile.TLSMode == "verify-full" {
		profile.TLSServerName = container.Name
	}
	return DatabaseDiscoveryCandidate{Profile: profile, Address: address, PortSuggested: !listeners[profile.Port]}
}
