package service

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const collectorName = "termferry-collector"
const legacyCollectorName = "termferry-container-collector"

// Resolve both names so history reads can use the container ID even during a rename.
const collectorLookup = `
find_collector() {
  collector_name=` + collectorName + `
  collector=$(docker ps -a --filter "name=^/${collector_name}$" --format '{{.ID}}') || return $?
  if [ -z "$collector" ]; then
    collector_name=` + legacyCollectorName + `
    collector=$(docker ps -a --filter "name=^/${collector_name}$" --format '{{.ID}}') || return $?
  fi
  if [ -n "$collector" ]; then
    [ "$(docker container inspect --format '{{index .Config.Labels "io.termferry.container-collector"}}' "$collector")" = 1 ] ||
      { echo "The collector container name is already in use" >&2; return 1; }
  fi
}
rename_collector() {
  if [ -n "$collector" ] && [ "$collector_name" = "` + legacyCollectorName + `" ]; then
    docker rename "$collector" ` + collectorName + ` >/dev/null ||
      [ "$(docker container inspect --format '{{.Name}}' "$collector")" = "/` + collectorName + `" ]
  fi
}
`

//go:embed collector_images.json
var collectorImagesJSON []byte

var collectorRepository = regexp.MustCompile(`^[a-z0-9.-]+/[a-z0-9_-]+/[a-z0-9_.-]+$`)

const collectorProgressMarker = "TERMFERRY_COLLECTOR_PROGRESS "

const collectorMarker = "TERMFERRY_COLLECTOR_RESULT\n"

type RemoteCollectorState struct {
	Status      string            `json:"status"`
	Interval    int               `json:"interval"`
	Days        int               `json:"days"`
	DiskIO      bool              `json:"diskIO"`
	MemoryTotal uint64            `json:"memoryTotal"`
	Latest      []ContainerSample `json:"latest"`
}

func (s *Service) collectorCommand(ctx context.Context, workspaceID, command string, onLine ...func(string)) (string, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	output, err := readDockerOutput(ctx, ws.conn, command, 4<<20, onLine...)
	if err != nil {
		return "", err
	}
	if output.Truncated {
		return "", errors.New("collector response exceeds size limit")
	}
	return output.Text, nil
}

func (s *Service) ConfigureRemoteCollector(ctx context.Context, workspaceID string, interval, days int, diskIO bool, progress func(stage, image string)) error {
	install := interval == 0 && days == 0
	if !install && (interval < 10 || interval > 3600 || days < 1 || days > 365) {
		return errors.New("expected interval 10–3600 seconds and retention 1–365 days")
	}
	var repositories []string
	if err := json.Unmarshal(collectorImagesJSON, &repositories); err != nil {
		return fmt.Errorf("read collector image repositories: %w", err)
	}
	images := make([]string, 0, len(repositories))
	for _, repo := range repositories {
		if repo != "" {
			if !collectorRepository.MatchString(repo) {
				return errors.New("invalid collector image repository")
			}
			images = append(images, repo+":latest")
		}
	}
	command := `progress() { printf '\nTERMFERRY_COLLECTOR_PROGRESS %s\n' "$*"; }
progress checking
command -v docker >/dev/null 2>&1 || { echo "请先安装 Docker" >&2; exit 1; }
test -r /sys/fs/cgroup/cgroup.controllers || { echo "Linux Docker with cgroup v2 is required" >&2; exit 1; }
` + collectorLookup + `
find_collector && rename_collector || exit $?
existing="$collector"
`
	if install {
		command += `if [ -n "$existing" ]; then progress verifying; fi
if [ -n "$existing" ] && docker exec "$existing" /collector latest >/dev/null 2>&1; then
  exit 0
fi
image=
for candidate in ` + strings.Join(images, " ") + `; do
  command -v timeout >/dev/null 2>&1 || { echo "The timeout utility is required to pull a collector image" >&2; exit 1; }
  progress pulling "$candidate"
  pull_output=$(timeout -s KILL 60s docker pull "$candidate" 2>&1)
  pull_status=$?
  case "$pull_status" in
    0) ;;
    124|137)
      printf '%s: %s\n' "$candidate" 'docker pull timed out after 60 seconds' >&2
      continue ;;
    *)
      printf '%s: docker pull failed (exit %s)\n' "$candidate" "$pull_status" >&2
      printf '%s\n' "$pull_output" | tail -c 400 >&2
      continue ;;
  esac
  image="$candidate"
  break
done
[ -n "$image" ] || { echo "No collector image could be pulled from the server" >&2; exit 1; }
progress starting
if [ -n "$existing" ]; then
  docker rm -f "$existing" >/dev/null || exit $?
fi
docker run -d --name ` + collectorName + ` --restart unless-stopped --network none --read-only \
  --cap-drop ALL --security-opt no-new-privileges --log-opt max-size=1m --log-opt max-file=2 \
  --mount type=bind,src=/sys/fs/cgroup,dst=/host-cgroup,readonly \
  --mount type=volume,src=termferry-container-metrics,dst=/data "$image" >/dev/null || exit $?
progress verifying
# The container process creates the database before its first sample.
for attempt in 1 2 3 4 5; do
  if docker exec ` + collectorName + ` /collector latest >/dev/null 2>&1; then
    exit 0
  fi
  sleep 1
done
docker exec ` + collectorName + ` /collector latest >/dev/null
`
	} else {
		command += fmt.Sprintf(`[ -n "$existing" ] || { echo "请先安装采集器" >&2; exit 1; }
progress configuring
docker exec "$existing" /collector configure %d %d %t || exit $?
progress starting
docker restart "$existing" >/dev/null
`, interval, days, diskIO)
	}
	_, err := s.collectorCommand(ctx, workspaceID, command, func(line string) {
		message, ok := strings.CutPrefix(line, collectorProgressMarker)
		if !ok || progress == nil {
			return
		}
		stage, image, _ := strings.Cut(message, " ")
		progress(stage, image)
	})
	return err
}

func (s *Service) QueryRemoteCollector(ctx context.Context, workspaceID, containerID string, minutes int) (RemoteCollectorState, error) {
	var command string
	if containerID != "" {
		if !dockerContainerID.MatchString(containerID) || minutes < 1 || minutes > 365*1440 {
			return RemoteCollectorState{}, errors.New("invalid container history request")
		}
		command = collectorHistoryCommand(containerID, minutes)
	}
	if containerID == "" {
		command = collectorQueryPrefix + `awk '/^MemTotal:/ { printf "TERMFERRY_HOST_MEMORY %.0f\n", $2 * 1024; exit }' /proc/meminfo 2>/dev/null || true
if ! command -v docker >/dev/null 2>&1; then
  echo '{"status":"docker_missing"}'
  exit 0
fi
find_collector && rename_collector || exit $?
if [ -z "$collector" ]; then
  echo '{"status":"missing"}'
elif report=$(docker exec "$collector" /collector latest); then
  printf '%s\n' "$report"
else
  echo '{"status":"repair"}'
fi`
	}
	output, err := s.collectorCommand(ctx, workspaceID, command)
	if err != nil {
		return RemoteCollectorState{}, err
	}
	_, payload, found := strings.Cut(output, collectorMarker)
	if !found {
		return RemoteCollectorState{}, errors.New("missing collector response")
	}
	var state RemoteCollectorState
	if containerID == "" {
		memoryTotal, report := collectorHostMemory(payload)
		err = json.Unmarshal([]byte(report), &state)
		state.MemoryTotal = memoryTotal
		if err == nil && state.Status == "" {
			if state.Interval < 10 || state.Days < 1 {
				state.Status = "repair"
			} else {
				state.Status = "ready"
			}
		}
	} else {
		err = json.Unmarshal([]byte(payload), &state.Latest)
	}
	return state, err
}

const collectorQueryPrefix = "printf '\\n%s\\n' TERMFERRY_COLLECTOR_RESULT; " + collectorLookup

func collectorHistoryCommand(containerID string, minutes int) string {
	return collectorHistoryInvocation(containerID, strconv.Itoa(minutes))
}

// The duration expression is supplied by fixed Go command builders.
func collectorHistoryInvocation(containerID, durationExpression string) string {
	return collectorQueryPrefix + `find_collector || exit $?
[ -n "$collector" ] || { echo "Collector container was not found" >&2; exit 1; }
docker exec "$collector" /collector history ` + quoteUserCommand(containerID) + " " + durationExpression
}

// Memory is read from the host, not from the collector container's cgroup limit.
func collectorHostMemory(payload string) (uint64, string) {
	const marker = "TERMFERRY_HOST_MEMORY "
	if !strings.HasPrefix(payload, marker) {
		return 0, payload
	}
	header, report, _ := strings.Cut(payload, "\n")
	total, _ := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(header, marker)), 10, 64)
	return total, report
}
