#!/bin/sh
# Executed over the active SSH connection. Only install mode runs as root.
set -eu
export LC_ALL=C
os=$(uname -s)
arch=$(uname -m)
ID=
PRETTY_NAME=
VERSION_CODENAME=
UBUNTU_CODENAME=
service_manager=
package_manager=
repo_distro=

if [ "$os" = Linux ]; then
  if [ -r /etc/os-release ]; then . /etc/os-release; fi
  if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
    service_manager=systemd
  elif command -v rc-service >/dev/null 2>&1 && command -v rc-update >/dev/null 2>&1; then
    service_manager=openrc
  fi
  case "$arch:$ID" in
    x86_64:ubuntu|aarch64:ubuntu|x86_64:debian|aarch64:debian)
      repo_distro=$ID
      package_manager=apt-get
      ;;
    x86_64:fedora|aarch64:fedora)
      repo_distro=fedora
      package_manager=dnf
      ;;
    x86_64:rhel|aarch64:rhel|x86_64:rocky|aarch64:rocky|x86_64:almalinux|aarch64:almalinux)
      repo_distro=rhel
      package_manager=dnf
      ;;
    x86_64:centos|aarch64:centos)
      repo_distro=centos
      package_manager=dnf
      ;;
    x86_64:alpine|aarch64:alpine)
      package_manager=apk
      ;;
  esac
fi

engine=
compose=
docker_cli=$(docker --version 2>/dev/null || true)
case "$docker_cli" in
  'Docker version '*)
    engine=$docker_cli
    compose=$(docker compose version --short 2>/dev/null || true)
    ;;
esac

local_docker() (
  unset DOCKER_CONTEXT
  # Check only local Unix sockets, irrespective of DOCKER_HOST or the selected context.
  timeout 4 docker --host "unix://${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/docker.sock" version --format '{{.Server.Version}}' >/dev/null 2>&1 ||
    timeout 4 docker --host unix:///var/run/docker.sock version --format '{{.Server.Version}}' >/dev/null 2>&1
)

docker_service_running() {
  case "$service_manager" in
    systemd) systemctl is-active --quiet docker ;;
    openrc) rc-service docker status >/dev/null 2>&1 ;;
    *) return 1 ;;
  esac
}

running=no
user_access=no
if [ -n "$engine" ]; then
  if local_docker; then
    user_access=yes
    running=yes
  elif docker_service_running; then
    running=yes
  fi
fi

if [ "${1:-}" = probe ]; then
  action=
  blocker=
  if [ -z "$engine" ]; then action=install
  elif [ -z "$compose" ]; then action=compose
  elif [ "$running" = no ]; then action=start
  fi

  if [ -n "$action" ]; then
    if [ -z "$engine" ] && command -v docker >/dev/null 2>&1; then
      blocker='服务器上的 docker 命令由其他软件提供，请先处理命令冲突。'
    elif [ "$action" != start ] && ! command -v "$package_manager" >/dev/null 2>&1; then
      blocker='当前 Linux 发行版或架构没有可用的 Docker 安装方式。'
    elif [ "$running" = no ] && [ -z "$service_manager" ]; then
      blocker='未检测到用于启动 Docker 的 systemd 或 OpenRC。'
    elif [ "$(id -u)" != 0 ] && ! printf 'exit 0\n' | sudo -n -- sh -s -- install >/dev/null 2>&1; then
      blocker='安装或启动 Docker 需要 root 或免密 sudo。'
    fi
  fi
  printf 'TERMFERRY_DOCKER_STATUS\n%s\n%s\n%s\n%s\n%s\n%s\n%s\n' \
    "${PRETTY_NAME:-$os} ($arch)" "$engine" "$compose" "$running" "$user_access" "$action" "$blocker"
  exit 0
fi

operation=${1:-}
case "$operation" in install|compose|start) ;; *) exit 2 ;; esac
[ "$(id -u)" = 0 ] || exit 2
temp_dir=
cleanup_install() {
  if [ -n "$temp_dir" ]; then rm -rf -- "$temp_dir"; fi
  if command -v flock >/dev/null 2>&1; then flock -u 9; fi
}
if command -v flock >/dev/null 2>&1; then
  exec 9>/run/termferry-docker.lock
  flock -n 9 || { printf 'Docker installation is already in progress\n' >&2; exit 1; }
fi
trap cleanup_install EXIT

install_packages() {
  case "$package_manager" in
    apt-get)
      export DEBIAN_FRONTEND=noninteractive
      apt-get update
      if { [ "$operation" = install ] && [ -z "$engine" ]; } ||
        [ "$(dpkg-query -W -f='${db:Status-Status}' docker.io 2>/dev/null || true)" = installed ]; then
        # Prefer signed distribution packages when they include the Compose plugin.
        if [ "$repo_distro" = ubuntu ]; then
          native_compose=docker-compose-v2
        else
          native_compose=docker-compose
        fi
        candidate=$(apt-cache policy "$native_compose" | awk '/Candidate:/ { print $2; exit }')
        if [ -n "$candidate" ] && [ "$candidate" != '(none)' ] && dpkg --compare-versions "${candidate#*:}" ge 2; then
          set -- "$native_compose"
          if [ "$operation" = install ] && [ -z "$engine" ]; then set -- docker.io "$@"; fi
          apt-get install -y --no-remove --no-install-recommends "$@"
          return
        fi
      fi
      if ! grep -Eq "^(deb[[:space:]]|URIs:).*https://download[.]docker[.]com/linux/$repo_distro(/|[[:space:]]|$)" \
        /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources 2>/dev/null; then
        codename=${UBUNTU_CODENAME:-$VERSION_CODENAME}
        case "$codename" in
          ''|*[!a-z0-9-]*) printf 'Invalid distribution codename\n' >&2; return 1 ;;
        esac
        if ! command -v curl >/dev/null 2>&1; then
          apt-get install -y --no-remove ca-certificates curl
        fi
        install -m 0755 -d /etc/apt/keyrings
        curl -fsSL --max-time 60 "https://download.docker.com/linux/$repo_distro/gpg" -o "$temp_dir/docker.asc"
        install -m 0644 "$temp_dir/docker.asc" /etc/apt/keyrings/termferry-docker.asc
        cat > "$temp_dir/docker.sources" <<REPO
Types: deb
URIs: https://download.docker.com/linux/$repo_distro
Suites: $codename
Components: stable
Architectures: $(dpkg --print-architecture)
Signed-By: /etc/apt/keyrings/termferry-docker.asc
REPO
        install -m 0644 "$temp_dir/docker.sources" /etc/apt/sources.list.d/termferry-docker.sources
        apt-get update
      fi
      set -- docker-compose-plugin
      if [ "$operation" = install ] && [ -z "$engine" ]; then set -- docker-ce docker-ce-cli containerd.io docker-buildx-plugin "$@"; fi
      apt-get install -y --no-remove --no-install-recommends "$@"
      ;;
    dnf)
      if ! grep -qs '^\[docker-ce-stable\]' /etc/yum.repos.d/*.repo; then
        dnf install -y ca-certificates
        if ! command -v curl >/dev/null 2>&1; then dnf install -y curl; fi
        curl -fsSL --max-time 60 "https://download.docker.com/linux/$repo_distro/docker-ce.repo" -o "$temp_dir/docker-ce.repo"
        install -m 0644 "$temp_dir/docker-ce.repo" /etc/yum.repos.d/termferry-docker.repo
      fi
      set -- docker-compose-plugin
      if [ "$operation" = install ] && [ -z "$engine" ]; then set -- docker-ce docker-ce-cli containerd.io docker-buildx-plugin "$@"; fi
      dnf install -y "$@"
      ;;
    apk)
      set -- docker-cli-compose
      if [ "$operation" = install ] && [ -z "$engine" ]; then set -- docker "$@"; fi
      apk add "$@"
      ;;
    *) printf 'Unsupported Docker package manager\n' >&2; return 1 ;;
  esac
}

if [ "$operation" != start ] && { [ -z "$engine" ] || [ -z "$compose" ]; }; then
  temp_dir=$(mktemp -d)
  install_packages 9>&-
fi

if [ "${2:-}" != running ] && [ "$running" = no ] && ! docker_service_running; then
  case "$service_manager" in
    systemd) systemctl enable --now docker 9>&- ;;
    openrc)
      rc-update add docker default
      rc-service docker start 9>&-
      ;;
    *) printf 'Docker service manager unavailable\n' >&2; exit 1 ;;
  esac
fi

if [ "${2:-}" != running ]; then
  for attempt in 1 2 3 4 5; do
    if local_docker; then exit 0; fi
    sleep 1
  done
  printf 'Docker daemon is not responding on its local socket\n' >&2
  exit 1
fi
