import { commandText, commandUsage } from './commandLibrary';
import type { CommandLibrary } from './commandLibrary';

const linuxCommands = [
  'ls', 'ls -la', 'cd', 'pwd', 'mkdir -p', 'cp -r', 'mv', 'cat', 'less', 'head', 'tail -f',
  'grep -n', 'find . -name', 'sort', 'uniq -c', 'wc -l', 'stat', 'file', 'which', 'command -v',
  'df -h', 'du -sh', 'free -h', 'uptime', 'top', 'ps aux', 'uname -a', 'hostname', 'whoami', 'id',
  'cat /etc/os-release', 'lsblk', 'mount', 'env', 'printenv', 'date', 'timedatectl',
  'ip addr', 'ip route', 'ss -tuln', 'ping -c 4', 'curl -I', 'wget', 'dig', 'getent hosts',
  'ssh', 'scp', 'rsync -av', 'tar -tf', 'tar -czf', 'unzip -l',
  'systemctl status', 'systemctl list-units', 'journalctl -xe', 'journalctl -u', 'service --status-all',
  'apt list --installed', 'apt search', 'apt-cache policy', 'dpkg -l',
  'dnf list installed', 'dnf search', 'yum list installed', 'rpm -qa',
  'pacman -Q', 'pacman -Ss', 'zypper search', 'zypper info', 'apk info', 'apk search',
  'docker ps', 'docker images', 'docker logs', 'docker compose ps', 'docker compose logs',
  'podman ps', 'podman images', 'git status', 'git log --oneline', 'tmux ls', 'screen -ls',

  // 磁盘、进程和网络排查
  'df -i', 'lsblk -f', 'findmnt', 'vmstat 1', 'ps -eo pid,ppid,user,%cpu,%mem,comm --sort=-%cpu',
  'ip -br addr', 'ip -s link', 'ss -ltnp', 'hostnamectl',

  // 服务、启动日志和容器
  'systemctl --failed', 'systemctl list-timers', 'journalctl -b', 'journalctl -f',
  'rc-status', 'rc-update show', 'docker stats --no-stream', 'docker system df', 'docker compose config --quiet',

  // Debian 和 Ubuntu
  'apt show', 'apt list --upgradable', 'apt-cache depends', 'dpkg -L',

  // Fedora、RHEL 及兼容发行版
  'dnf info', 'dnf repolist', 'dnf check-upgrade', 'dnf check-update', 'yum check-update', 'rpm -qi',

  // Arch Linux、openSUSE 和 Alpine
  'pacman -Qi', 'pacman -Si', 'pacman -Qm', 'pacman -Ql',
  'zypper repos', 'zypper list-updates', 'zypper packages',
  'apk policy', 'apk info -L', 'apk list --upgradable',
];

export function suggestCommands(library: CommandLibrary, input: string) {
  const prefix = input.trimStart();
  if (!prefix) return [];
  const history = [...library.history].sort((a, b) =>
    commandUsage(library.historyCounts, commandText(b)) - commandUsage(library.historyCounts, commandText(a)));
  const seen = new Set<string>();
  return [...library.shortcuts.map(({ command }) => command), ...history, ...linuxCommands]
    .map((command) => commandText(command).trimStart())
    .filter((command) => {
      if (!command.startsWith(prefix) || command.length <= prefix.length || /[\x00-\x1f\x7f]/.test(command) || seen.has(command)) return false;
      seen.add(command);
      return true;
    })
    .slice(0, 10);
}
