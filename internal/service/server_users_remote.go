package service

// 账号创建需要 root 权限，授权文件始终以其所属用户的身份读写。
const remoteUserScript = `
set -eu
PATH=/usr/sbin:/sbin:/usr/bin:/bin:$PATH
action=$1
account=$2
role=$3
line=$4
manager=$5
fail() { printf '%s\n' "$*" >&2; exit 1; }
root() {
  if [ "$(id -u)" = 0 ]; then "$@"; else sudo -n -- "$@"; fi
}
[ "$(uname -s)" = Linux ] || fail '用户管理需要 Linux'
command -v getent >/dev/null || fail '服务器缺少 getent，无法查询 Linux 账号'
busybox_has() {
  command -v busybox >/dev/null && busybox --list | grep -Fxq "$1"
}

case "$action" in
  create|bind|revoke)
    command -v flock >/dev/null || fail '服务器缺少 flock，无法安全更新公钥授权'
    ;;
esac

if [ "$action" = create ]; then
  if getent passwd "$account" >/dev/null; then
    fail '远端账号已存在，请改用纳管已有用户'
  fi
  admin_group=
  if [ "$role" = admin ]; then
    command -v sudo >/dev/null || fail '服务器缺少 sudo，无法创建管理员账号'
    for group in sudo wheel; do
      if getent group "$group" >/dev/null; then
        admin_group=$group
        break
      fi
    done
    [ -n "$admin_group" ] || fail '服务器缺少 sudo 或 wheel 管理组'
  fi
  # 使用无法通过密码认证的占位值，避免无 PAM 的 OpenSSH 拒绝锁定账号的公钥登录。
  if command -v useradd >/dev/null; then
    set --
    if [ -n "$admin_group" ]; then set -- -G "$admin_group"; fi
    root useradd -m -s /bin/sh -p '*' "$@" -- "$account"
  elif busybox_has adduser && busybox_has chpasswd; then
    root busybox adduser -D -s /bin/sh "$account"
    printf '%s:*\n' "$account" | root busybox chpasswd -e
    if [ -n "$admin_group" ]; then
      root busybox addgroup "$account" "$admin_group"
    fi
  else
    fail '服务器缺少 useradd 或 BusyBox 账号管理工具'
  fi
fi

record=$(getent passwd "$account") || fail '远端账号不存在'
home=$(printf '%s\n' "$record" | cut -d: -f6)
case "$home" in /*) ;; *) fail '远端账号没有有效的家目录' ;; esac
[ "$home" != / ] || fail '远端账号没有独立的家目录'
[ "$action" != adopt ] || exit 0

# 在目标账号权限下修改文件，避免通过账号控制的路径执行特权写入。
script='
set -eu
umask 077
action=$1
line=$2
home=$3
file=$home/.ssh/authorized_keys
if [ "$action" = inspect ]; then
  if [ -e "$file" ]; then
    [ -f "$file" ] && [ ! -L "$file" ] || exit 1
    cat -- "$file"
  fi
  exit 0
fi
mkdir -p -- "$home/.ssh"
chmod 700 -- "$home/.ssh"
exec 9>"$home/.ssh/.termferry-authorized-keys.lock"
flock -x 9
tmp=$(mktemp "$home/.ssh/.authorized_keys.XXXXXX")
trap "rm -f -- \"\$tmp\"" EXIT
if [ -e "$file" ]; then
  [ -f "$file" ] && [ ! -L "$file" ] || exit 1
  cat -- "$file" >"$tmp"
fi
if [ "$action" = revoke ]; then
  if grep -Fxq -- "$line" "$tmp"; then
    TF_KEY_LINE=$line awk '"'"'$0 != ENVIRON["TF_KEY_LINE"]'"'"' "$file" >"$tmp"
  else
    blob=$(printf "%s\n" "$line" | awk '"'"'{print $(NF-1)}'"'"')
    if TF_KEY_BLOB=$blob awk '"'"'$1 !~ /^#/ { for (i=1; i<=NF; i++) if ($i==ENVIRON["TF_KEY_BLOB"]) found=1 } END {exit !found}'"'"' "$tmp"; then
      printf "%s\n" "远端授权行已修改，请先核对该密钥" >&2
      exit 1
    fi
    exit 0
  fi
elif ! grep -Fxq -- "$line" "$tmp"; then
  blob=$(printf "%s\n" "$line" | awk '"'"'{print $(NF-1)}'"'"')
  if TF_KEY_BLOB=$blob awk '"'"'$1 !~ /^#/ { for (i=1; i<=NF; i++) if ($i==ENVIRON["TF_KEY_BLOB"]) found=1 } END {exit !found}'"'"' "$tmp"; then
    printf "%s\n" "公钥已存在，且授权行与本次设置不同" >&2
    exit 1
  fi
  if [ -s "$tmp" ] && [ -n "$(tail -c 1 -- "$tmp")" ]; then printf "\n" >>"$tmp"; fi
  printf "%s\n" "$line" >>"$tmp"
fi
mv -fT -- "$tmp" "$file"
'
run_as_account() {
  if [ "$account" = "$manager" ]; then
    sh -c "$script" termferry "$action" "$line" "$home"
  elif command -v runuser >/dev/null; then
    root runuser -u "$account" -- sh -c "$script" termferry "$action" "$line" "$home"
  elif busybox_has su; then
    root busybox su -s /bin/sh "$account" -c "$script" termferry "$action" "$line" "$home"
  elif command -v sudo >/dev/null; then
    sudo -n -u "$account" -- sh -c "$script" termferry "$action" "$line" "$home"
  else
    fail '服务器缺少 runuser、BusyBox su 或 sudo，无法切换到目标账号'
  fi
}
if ! run_as_account; then
  if [ "$action" = create ]; then
    fail '账号已创建，公钥下发失败。可通过「纳管已有用户」继续绑定。'
  fi
  exit 1
fi
`
