#!/bin/sh
# Loaded by the SSH command before invoking apply_mirrors.
set -eu
export LC_ALL=C

read_mirror_config() {
  config=/etc/docker/daemon.json
  [ ! -d /etc/docker ] || [ -x /etc/docker ] || return 1
  if [ -L "$config" ]; then
    printf 'TERMFERRY_MIRRORS_LINK\n'
  elif [ -f "$config" ]; then
    printf 'TERMFERRY_MIRRORS_PRESENT\n'
    cat "$config"
  elif [ ! -e "$config" ]; then
    printf 'TERMFERRY_MIRRORS_ABSENT\n'
  else
    return 1
  fi
}

mirror_api() (
  unset DOCKER_CONTEXT
  timeout 4 docker -H unix:///var/run/docker.sock info --format '{{json .RegistryConfig.Mirrors}}' 2>/dev/null
)

restart_docker_for_mirrors() {
  if [ -d /run/systemd/system ] && systemctl cat docker.service >/dev/null 2>&1; then
    systemctl restart docker.service 9>&-
  elif command -v rc-service >/dev/null 2>&1 && rc-service -e docker; then
    rc-service docker restart 9>&-
  else
    printf 'Docker system service was not found (systemd or OpenRC)\n' >&2
    return 1
  fi
}

apply_mirrors() {
  [ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] || return 1
  config=/etc/docker/daemon.json
  expected_config=$1
  expected_mirrors=$2
  if command -v flock >/dev/null 2>&1; then
    exec 9>/run/termferry-docker.lock
    flock -n 9 || { printf 'A Docker operation is already in progress\n' >&2; return 1; }
  fi

  current_config=absent
  if [ -L "$config" ] || { [ -e "$config" ] && [ ! -f "$config" ]; }; then
    printf 'Docker daemon.json is not a regular file\n' >&2
    return 1
  fi
  if [ -f "$config" ]; then
    digest=$(sha256sum "$config")
    current_config=${digest%% *}
  fi
  if [ "$expected_config" != "$current_config" ]; then
    printf 'Docker daemon.json changed. Refresh and try again\n' >&2
    return 1
  fi

  umask 077
  mkdir -p /etc/docker
  temp_dir=$(mktemp -d /etc/docker/.termferry-mirrors.XXXXXX)
  trap 'rm -rf -- "$temp_dir"; if command -v flock >/dev/null 2>&1; then flock -u 9; fi' EXIT
  if [ "$current_config" != absent ]; then
    cp -p "$config" "$temp_dir/original"
    cp -p "$config" "$temp_dir/daemon.json"
  fi
  cat > "$temp_dir/daemon.json"
  if ! dockerd --validate --config-file "$temp_dir/daemon.json" >/dev/null 2>&1; then
    printf 'Docker rejected the updated daemon configuration\n' >&2
    return 1
  fi

  # Mirror changes may require a restart to take effect across supported versions.
  if ! { [ -d /run/systemd/system ] && systemctl cat docker.service >/dev/null 2>&1; } &&
    ! { command -v rc-service >/dev/null 2>&1 && rc-service -e docker; }; then
    printf 'Docker system service was not found (systemd or OpenRC)\n' >&2
    return 1
  fi
  mv -f "$temp_dir/daemon.json" "$config"
  if command -v restorecon >/dev/null 2>&1; then restorecon "$config" || true; fi

  if restart_docker_for_mirrors; then
    for attempt in 1 2 3 4 5; do
      if actual_mirrors=$(mirror_api); then
        [ "$actual_mirrors" = "$expected_mirrors" ] && return 0
        [ "$expected_mirrors" = '[]' ] && [ "$actual_mirrors" = null ] && return 0
        break
      fi
      sleep 1
    done
  fi

  if [ "$current_config" = absent ]; then
    rm -f "$config"
  else
    if ! mv -f "$temp_dir/original" "$config"; then
      trap - EXIT
      if command -v flock >/dev/null 2>&1; then flock -u 9; fi
      printf 'Unable to restore daemon.json. Previous configuration saved at %s/original\n' "$temp_dir" >&2
      return 1
    fi
    if command -v restorecon >/dev/null 2>&1; then restorecon "$config" || true; fi
  fi
  if restart_docker_for_mirrors; then
    printf 'Docker did not apply the mirror list. The previous configuration was restored\n' >&2
  else
    printf 'The previous configuration was restored, but Docker could not restart\n' >&2
  fi
  return 1
}
