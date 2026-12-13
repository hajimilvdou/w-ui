#!/bin/sh
set -eu

# W-UI Master Universal Multi-Distro One-Click Installer (Debian 11/12/13, Ubuntu 20/22/24, Rocky/Alma/RHEL 9, Fedora, Arch, Alpine)
# Supports:
#   - Zero-arg interactive TTY wizard (`sudo sh install-master.sh` or `sudo bash install-master.sh`)
#   - Unattended CLI flags (`--binary`, `--repo`, `--version`, `--mirror`, `--sha256`, `--standalone`, `--enable-tls`, ...)
#   - Automatic amd64/arm64 architecture detection + curl/wget/auto-dep fetch + SHA256 verification
#   - SELinux Enforcing relabeling (Rocky/Alma/RHEL/Fedora) + auto firewalld/ufw port opening
#   - Native systemd + OpenRC (Alpine Linux) service installation
#   - Adaptive runtime GOMEMLIMIT/GOGC (scales cleanly from 256MB-512MB micro VPS up to large hosts)

export PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:${PATH:-}"

BIN_SRC=""
REPO="${WUI_REPO:-hajimilvdou/w-ui}"
VERSION="${WUI_VERSION:-latest}"
MIRROR="${WUI_MIRROR:-}"
SHA256_EXPECT=""
DATA_DIR="/var/lib/w-ui"
LISTEN_ADDR=":12889"
HTTPS_ADDR=":443"
HTTP_ADDR=":80"
STANDALONE="false"
ENABLE_TLS="false"
PROBE_MODE=""          # "" = keep existing / default OFF on fresh install; "on" | "off" | "purge"
NON_INTERACTIVE="false"
ARG_COUNT=$#

while [ $# -gt 0 ]; do
  case "$1" in
    --binary)          BIN_SRC="$2"; shift 2 ;;
    --repo)            REPO="$2"; shift 2 ;;
    --version)         VERSION="$2"; shift 2 ;;
    --mirror)          MIRROR="$2"; shift 2 ;;
    --sha256)          SHA256_EXPECT="$2"; shift 2 ;;
    --data-dir)        DATA_DIR="$2"; shift 2 ;;
    --listen)          LISTEN_ADDR="$2"; shift 2 ;;
    --https-addr)      HTTPS_ADDR="$2"; shift 2 ;;
    --http-addr)       HTTP_ADDR="$2"; shift 2 ;;
    --standalone)      STANDALONE="true"; shift 1 ;;
    --enable-tls)      ENABLE_TLS="true"; shift 1 ;;
    --with-probe|--enable-probe)    PROBE_MODE="on"; shift 1 ;;
    --no-probe|--disable-probe)     PROBE_MODE="off"; shift 1 ;;
    --purge-probe|--uninstall-probe) PROBE_MODE="purge"; shift 1 ;;
    --non-interactive) NON_INTERACTIVE="true"; shift 1 ;;
    -h|--help)
      cat <<'HELP'
W-UI Master Universal Installer

Usage:
  sudo sh install-master.sh [options]

Options:
  --binary <path|url>    Local binary path or direct HTTPS download URL
  --repo <owner/repo>    GitHub repository for automatic Release download (default: hajimilvdou/w-ui)
  --version <tag|latest> Release tag to install (default: latest)
  --mirror <prefix>      Optional GitHub download mirror prefix (e.g. https://ghfast.top/)
  --sha256 <hex>         Expected SHA-256 checksum for downloaded binary
  --data-dir <dir>       Persistent SQLite & certificate directory (default: /var/lib/w-ui)
  --listen <addr>        HTTP listen address (default: :12889)
  --standalone           Run Master + embedded local Agent all-in-one
  --enable-tls           Enable built-in ACME HTTPS listener (:443/:80)
  --with-probe           Enable optional public Probe & carrier latency module (OFF by default)
  --no-probe             Disable optional public Probe module (Pure Proxy Panel mode)
  --purge-probe          Disable Probe module and remove all probe history & custom skins
  --https-addr <addr>    HTTPS listen address when --enable-tls is set (default: :443)
  --http-addr <addr>     HTTP ACME/redirect address when --enable-tls is set (default: :80)
  --non-interactive      Skip interactive prompts even with zero args
HELP
      exit 0
      ;;
    *) echo "Unknown argument: $1" >&2; exit 1 ;;
  esac
done

if [ "$(id -u)" -ne 0 ]; then
  echo "Please run as root (sudo sh install-master.sh ...)" >&2
  exit 1
fi

ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64)  ARCH_TAG="amd64" ;;
  aarch64|arm64) ARCH_TAG="arm64" ;;
  *) echo "Unsupported CPU architecture: $ARCH" >&2; exit 1 ;;
esac

lower_str() {
  printf '%s' "$1" | tr '[:upper:]' '[:lower:]'
}

# Zero-arg interactive TTY wizard
if [ "$ARG_COUNT" -eq 0 ] && [ "$NON_INTERACTIVE" != "true" ] && [ -t 0 ]; then
  echo "=========================================="
  echo "  W-UI Master 交互式一键安装向导 (${ARCH_TAG})"
  echo "=========================================="
  printf "监听端口地址 [默认 :12889]: "
  read -r in_listen || true
  [ -n "${in_listen:-}" ] && LISTEN_ADDR="$in_listen"

  printf "数据持久化目录 [默认 /var/lib/w-ui]: "
  read -r in_data || true
  [ -n "${in_data:-}" ] && DATA_DIR="$in_data"

  printf "是否开启单机一体模式 (--standalone，本机同时充当节点)? [Y/n]: "
  read -r in_sa || true
  in_sa_l="$(lower_str "${in_sa:-}")"
  if [ -z "$in_sa_l" ] || [ "$in_sa_l" = "y" ] || [ "$in_sa_l" = "yes" ]; then
    STANDALONE="true"
  fi

  printf "是否开启公开探针与多线路拨测模块? (默认关闭=纯代理面板，日后可在面板随时开启) [y/N]: "
  read -r in_probe || true
  in_probe_l="$(lower_str "${in_probe:-}")"
  if [ "$in_probe_l" = "y" ] || [ "$in_probe_l" = "yes" ]; then
    PROBE_MODE="on"
  else
    PROBE_MODE="off"
  fi

  printf "是否开启内置 HTTPS 监听 (:443 / :80)? [y/N]: "
  read -r in_tls || true
  in_tls_l="$(lower_str "${in_tls:-}")"
  if [ "$in_tls_l" = "y" ] || [ "$in_tls_l" = "yes" ]; then
    ENABLE_TLS="true"
  fi

  if [ ! -x "/usr/local/bin/w-ui-master" ]; then
    printf "二进制路径/直链 URL (留空则从 GitHub Release 拉取): "
    read -r in_bin || true
    if [ -n "${in_bin:-}" ]; then
      BIN_SRC="$in_bin"
    else
      printf "GitHub 仓库 (owner/repo) [默认 %s]: " "${REPO:-hajimilvdou/w-ui}"
      read -r in_repo || true
      [ -n "${in_repo:-}" ] && REPO="$in_repo"
      printf "可选下载加速前缀 (如 https://ghfast.top/，留空直连): "
      read -r in_mirror || true
      [ -n "${in_mirror:-}" ] && MIRROR="$in_mirror"
    fi
  fi
fi

# --- BEGIN shared upgrade ---
# --- 主控与节点安装器均可独立下载。修改此段后运行 go generate ./scripts 同步 ---
# --- 安装进程和服务的工作目录可能不同，且路径会写入服务启动参数 ---
normalize_data_dir() {
  case "$DATA_DIR" in
    "") echo "数据目录不能为空" >&2; return 1 ;;
    /*) ;;
    *) DATA_DIR="$PWD/$DATA_DIR" ;;
  esac
  case "$DATA_DIR" in
    *[!a-zA-Z0-9./_-]*) echo "数据目录包含服务配置不支持的字符" >&2; return 1 ;;
  esac
}

service_active() {
  case "$INIT" in
    systemd) systemctl is-active --quiet "$APP.service" ;;
    openrc) rc-service "$APP" status ;;
    *) return 1 ;;
  esac
}

service_action() {
  if [ "$INIT" = systemd ]; then
    systemctl "$1" "$APP.service"
  else
    rc-service "$APP" "$1"
  fi
}

# --- Type=simple 可能在初始化失败前就返回成功，恢复旧服务时也要再确认 ---
service_ready() {
  sleep 1
  service_active >/dev/null 2>&1
}

# --- 同目录暂存，拒绝覆盖链接或目录。只有备份成功才允许替换 ---
save_previous() {
  if [ -L "$1" ] || { [ -e "$1" ] && [ ! -f "$1" ]; }; then
    echo "安装目标不是普通文件: $1" >&2
    return 1
  fi
  if [ -f "$1" ]; then
    cp -p "$1" "$2/previous"
  fi
}

restore_previous() {
  if [ -f "$2/previous" ]; then
    mv -f "$2/previous" "$1"
  else
    rm -f "$1"
  fi
}

finish_upgrade() {
  rc=$1
  trap - EXIT HUP INT TERM
  set +e
  failed=0
  if [ "$COMMITTED" != yes ]; then
    if [ "$START_ATTEMPTED" = yes ] && [ "$WAS_ACTIVE" = no ]; then
      service_action stop || echo "请检查 $APP 服务是否停止" >&2
    fi
    if [ "$TOKEN_CHANGED" = yes ]; then
      restore_previous "$DATA_DIR/w-ui-install.token" "$TOKEN_STAGE" || failed=1
    fi
    if [ "$BIN_CHANGED" = yes ]; then
      restore_previous "$INSTALL_BIN" "$BIN_STAGE" || failed=1
      if [ -f "$INSTALL_BIN" ]; then restore_selinux "$INSTALL_BIN"; fi
    fi
    if [ "$UNIT_CHANGED" = yes ]; then
      restore_previous "$UNIT" "$UNIT_STAGE" || failed=1
      if [ "$INIT" = systemd ]; then systemctl daemon-reload || failed=1; fi
    fi
    if [ "$WAS_ACTIVE" = yes ] && [ "$SERVICE_TOUCHED" = yes ] && [ "$failed" = 0 ]; then
      if ! service_action restart || ! service_ready; then
        echo "旧版 $APP 未能恢复运行，请检查服务日志" >&2
        failed=1
      fi
    fi
    if [ "$failed" != 0 ]; then
      echo "恢复未完成，请检查 $APP，已保留暂存目录 $BIN_STAGE $UNIT_STAGE $TOKEN_STAGE" >&2
      exit 1
    fi
    if [ "$rc" = 0 ]; then rc=1; fi
  fi
  for work in "$BIN_STAGE" "$UNIT_STAGE" "$TOKEN_STAGE"; do
    [ -n "$work" ] || continue
    rm -f "$work/next" "$work/previous" "$work/checksums"
    rmdir "$work" || echo "无法清理安装目录 $work" >&2
  done
  exit "$rc"
}

begin_upgrade() {
  TOKEN_STAGE=""
  TOKEN_CHANGED=no
  COMMITTED=no
  WAS_ACTIVE=no
  SERVICE_TOUCHED=no
  START_ATTEMPTED=no
  BIN_CHANGED=no
  UNIT_CHANGED=no
  UNIT_STAGE=""
  BIN_STAGE="$(mktemp -d "$INSTALL_BIN.install.XXXXXXXX")"
  trap 'finish_upgrade $?' EXIT
  trap 'exit 1' HUP INT TERM
  if [ -n "$UNIT" ]; then
    UNIT_STAGE="$(mktemp -d "$UNIT.install.XXXXXXXX")"
    save_previous "$UNIT" "$UNIT_STAGE"
    if service_active >/dev/null 2>&1; then WAS_ACTIVE=yes; fi
  fi
}

check_candidate() {
  # --- 与在线升级一样，先核对可执行性和程序角色 ---
  version_output="$("$candidate" --version)" || return 1
  case "$version_output" in
    "$APP "*) ;;
    *) echo "候选程序与 $APP 不匹配" >&2; return 1 ;;
  esac
  if [ "$APP" = w-ui-agent ] && [ -n "${INSTALL_TOKEN:-}" ]; then
    if ! "$candidate" --help 2>&1 | grep -q -- '-bootstrap-token'; then
      echo "该节点版本不支持安全注册，请使用与安装脚本配套的节点版本" >&2
      return 1
    fi
  fi
}

activate_binary() {
  candidate="$BIN_STAGE/next"
  chmod 0755 "$candidate"
  restore_selinux "$candidate"
  check_candidate
  save_previous "$INSTALL_BIN" "$BIN_STAGE"
  BIN_CHANGED=yes
  mv -f "$candidate" "$INSTALL_BIN"
  restore_selinux "$INSTALL_BIN"
}

activate_service() {
  if [ "$INIT" = systemd ]; then
    chmod 0644 "$UNIT_STAGE/next"
  else
    chmod 0755 "$UNIT_STAGE/next"
  fi
  UNIT_CHANGED=yes
  mv -f "$UNIT_STAGE/next" "$UNIT"
  if [ "$INIT" = systemd ]; then systemctl daemon-reload; fi
  SERVICE_TOUCHED=yes
  START_ATTEMPTED=yes
  service_action restart
  # --- 首次注册的节点允许服务管理器在主控暂不可达时自动重试 ---
  if { [ "$APP" != w-ui-agent ] || [ -f "$BIN_STAGE/previous" ]; } && ! service_ready; then
    echo "$APP 启动后未保持运行，正在恢复" >&2
    return 1
  fi
  if [ "$INIT" = systemd ]; then
    systemctl enable "$APP.service"
  else
    rc-update add "$APP" default
  fi
  COMMITTED=yes
}

ensure_downloader() {
  if command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1; then
    return 0
  fi
  echo "Installing curl and ca-certificates..."
  if command -v apt-get >/dev/null 2>&1; then
    DEBIAN_FRONTEND=noninteractive apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl ca-certificates
  elif command -v dnf >/dev/null 2>&1; then
    dnf install -y -q curl ca-certificates
  elif command -v yum >/dev/null 2>&1; then
    yum install -y -q curl ca-certificates
  elif command -v apk >/dev/null 2>&1; then
    apk add --no-cache curl ca-certificates
  elif command -v pacman >/dev/null 2>&1; then
    pacman -Sy --noconfirm --needed curl ca-certificates
  elif command -v zypper >/dev/null 2>&1; then
    zypper --non-interactive install -y curl ca-certificates
  else
    echo "ERROR: Neither curl nor wget found and no supported package manager detected." >&2
    exit 1
  fi
}

download_file() {
  url="$1"
  dest="$2"
  ensure_downloader
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$url" -o "$dest"
  else
    wget -qO "$dest" "$url"
  fi
}

restore_selinux() {
  target="$1"
  if command -v restorecon >/dev/null 2>&1; then
    restorecon -F "$target" >/dev/null 2>&1 || true
  elif command -v chcon >/dev/null 2>&1; then
    chcon -t bin_t "$target" >/dev/null 2>&1 || true
  fi
}

verify_sha256() {
  file="$1"
  expected="$2"
  if [ "${#expected}" -ne 64 ]; then
    echo "缺少有效的 SHA-256 校验值，请检查发布清单或提供 --sha256" >&2
    return 1
  fi
  case "$expected" in
    *[!0-9a-fA-F]*) echo "SHA-256 格式错误" >&2; return 1 ;;
  esac
  if ! command -v sha256sum >/dev/null 2>&1; then
    echo "无法校验更新包，系统缺少 sha256sum" >&2
    return 1
  fi
  checksum_line="$(sha256sum "$file")" || return 1
  actual="$(printf '%s\n' "$checksum_line" | awk '{print $1}')"
  if [ "$(lower_str "$actual")" != "$(lower_str "$expected")" ]; then
    echo "SHA-256 校验失败" >&2
    return 1
  fi
  echo "SHA-256 verified OK ($(printf '%s' "$actual" | cut -c1-12)...)"
  return 0
}

fetch_from_github_release() {
  repo="$1"
  ver="$2"
  asset="${APP}-linux-${ARCH_TAG}"
  if [ "$ver" = "latest" ]; then
    base_url="https://github.com/${repo}/releases/latest/download"
  else
    base_url="https://github.com/${repo}/releases/download/${ver}"
  fi
  dl_url="${MIRROR}${base_url}/${asset}"
  sums_url="${MIRROR}${base_url}/SHA256SUMS"

  echo "Downloading ${asset} ..."
  download_file "$dl_url" "$BIN_STAGE/next"

  if [ -z "$SHA256_EXPECT" ]; then
    sums_tmp="$BIN_STAGE/checksums"
    if download_file "$sums_url" "$sums_tmp" 2>/dev/null; then
      SHA256_EXPECT="$(awk -v name="$asset" 'NF == 2 && ($2 == name || $2 == "*" name) {print $1}' "$sums_tmp")"
    fi
  fi
  verify_sha256 "$BIN_STAGE/next" "$SHA256_EXPECT"
}

prepare_install() {
  INIT=""
  UNIT=""
  if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    INIT=systemd
    UNIT="/etc/systemd/system/$APP.service"
  elif command -v rc-service >/dev/null 2>&1 && [ -d /etc/init.d ]; then
    INIT=openrc
    UNIT="/etc/init.d/$APP"
  fi
  begin_upgrade
  if [ -n "$BIN_SRC" ]; then
    case "$BIN_SRC" in
      http://*|https://*)
        download_file "$BIN_SRC" "$BIN_STAGE/next"
        verify_sha256 "$BIN_STAGE/next" "$SHA256_EXPECT"
        ;;
      *)
        cp -- "$BIN_SRC" "$BIN_STAGE/next"
        if [ -n "$SHA256_EXPECT" ]; then
          verify_sha256 "$BIN_STAGE/next" "$SHA256_EXPECT"
        fi
        ;;
    esac
    activate_binary
  elif [ -n "$REPO" ]; then
    fetch_from_github_release "$REPO" "$VERSION"
    activate_binary
  elif [ ! -x "$INSTALL_BIN" ]; then
    echo "首次安装需要提供程序文件或发布仓库" >&2
    return 1
  fi
}
# --- END shared upgrade ---

# --- 参数会直接写入 systemd 和 OpenRC，先校验格式，再做任何安装操作 ---
normalize_listener() {
  case "$1" in
    *:*) host="${1%:*}" ;;
    *) host="" ;;
  esac
  port="${1##*:}"
  case "$host" in
    *[!][a-zA-Z0-9:._-]*) return 1 ;;
    \[*:*\])
      inner="${host#\[}"
      case "${inner%\]}" in *[!a-fA-F0-9:.]*) return 1 ;; esac ;;
    *'['*|*']'*|*:*|-*) return 1 ;;
  esac
  case "$port" in
    ""|*[!0-9]*|??????*) return 1 ;;
  esac
  while [ "${port#0}" != "$port" ]; do port="${port#0}"; done
  [ -n "$port" ] && [ "$port" -le 65535 ] || return 1
  printf '%s:%s\n' "$host" "$port"
}

check_listener() {
  normalize_listener "$2" || {
    echo "$1 需要有效的监听地址和 1-65535 之间的端口" >&2
    return 1
  }
}

# --- HTTPS 和 HTTP-01 可能未启用或端口被占用，不能仅凭服务状态放行 ---
master_listeners() {
  if command -v ss >/dev/null 2>&1; then
    ss -H -lntp 2>/dev/null || return 1
  elif command -v netstat >/dev/null 2>&1; then
    netstat -lntp 2>/dev/null || return 1
  else
    return 1
  fi
}

open_firewall_port() {
  case "${1%:*}" in
    ""|0.0.0.0|'[::]') ;;
    *) echo "已指定监听主机，跳过全局放行 $1，请按需配置防火墙" >&2; return 0 ;;
  esac
  port="${1##*:}"
  if ! printf '%s\n' "$listeners" | awk -v p=":$port" '
    ($4 == "*" p || $4 == "0.0.0.0" p || $4 == "[::]" p || $4 == "::" p) &&
    (/\("w-ui-master",/ || $7 ~ /^[0-9]+\/w-ui-master$/) { found=1 }
    END { exit !found }
  '; then
    echo "未确认主控监听 $port/tcp，跳过自动放行" >&2
    return 0
  fi

  if [ "$firewall" = firewalld ]; then
    # --- 分别写入运行及持久规则，避免全局 reload 清掉其他临时规则 ---
    if firewall-cmd --add-port="${port}/tcp" >/dev/null 2>&1 &&
       firewall-cmd --permanent --add-port="${port}/tcp" >/dev/null 2>&1; then
      echo "Firewalld: allowed ${port}/tcp"
      return 0
    fi
  elif ufw allow "${port}/tcp" >/dev/null 2>&1; then
    echo "UFW: allowed ${port}/tcp"
    return 0
  fi
  echo "$firewall 未能完整放行 $port/tcp，请检查防火墙规则" >&2
}

configure_firewall() {
  if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
    firewall=firewalld
  elif command -v ufw >/dev/null 2>&1 && LC_ALL=C ufw status 2>/dev/null | grep -qi "status: active"; then
    firewall=ufw
  else
    return 0
  fi
  if ! listeners="$(master_listeners)"; then
    echo "无法获取监听信息，跳过自动放行，请检查防火墙规则" >&2
    return 0
  fi
  open_firewall_port "$LISTEN_ADDR"
  if [ "$ENABLE_TLS" = true ]; then
    open_firewall_port "$HTTPS_ADDR"
    if [ "${HTTPS_ADDR##*:}" = 443 ]; then open_firewall_port "$HTTP_ADDR"; fi
  fi
}

normalize_data_dir
LISTEN_ADDR="$(check_listener --listen "$LISTEN_ADDR")"
if [ "$ENABLE_TLS" = true ]; then
  HTTPS_ADDR="$(check_listener --https-addr "$HTTPS_ADDR")"
  HTTP_ADDR="$(check_listener --http-addr "$HTTP_ADDR")"
fi

APP=w-ui-master
INSTALL_BIN="/usr/local/bin/$APP"
mkdir -p "$DATA_DIR" /etc/w-ui /usr/local/bin
prepare_install

apply_probe_mode() {
  if [ "$PROBE_MODE" = "purge" ]; then
    "$INSTALL_BIN" --data-dir "$DATA_DIR" --purge-probe
  else
    "$INSTALL_BIN" --data-dir "$DATA_DIR" --set-probe "$PROBE_MODE"
  fi
}

# Apply optional Probe module mode (default is OFF on fresh install; panel UI toggle persists across restarts).
if [ -n "$PROBE_MODE" ]; then
  if [ "$WAS_ACTIVE" = yes ]; then
    SERVICE_TOUCHED=yes
    service_action stop
  fi
  apply_probe_mode
fi

EXTRA_FLAGS=""
if [ "$STANDALONE" = "true" ]; then
  EXTRA_FLAGS="${EXTRA_FLAGS} --standalone"
fi
if [ "$ENABLE_TLS" = "true" ]; then
  EXTRA_FLAGS="${EXTRA_FLAGS} --enable-tls --https-addr ${HTTPS_ADDR} --http-addr ${HTTP_ADDR}"
fi

print_startup_summary() {
  init_sys="$1"
  start_epoch="$2"
  admin_url=""
  user_url=""
  probe_line=""
  i=0
  while [ "$i" -lt 16 ]; do
    if [ "$init_sys" = "systemd" ]; then
      log_buf="$(journalctl -u w-ui-master --since "@${start_epoch}" --no-pager 2>/dev/null || journalctl -u w-ui-master -n 40 --no-pager 2>/dev/null || true)"
    else
      log_buf="$(tail -n 40 /var/log/w-ui-master.log 2>/dev/null || true)"
    fi
    admin_url="$(printf '%s\n' "$log_buf" | sed -n 's/.*Admin Console:[[:space:]]*\(https\{0,1\}:\/\/[^[:space:]]*\).*/\1/p' | tail -n 1)"
    user_url="$(printf '%s\n' "$log_buf" | sed -n 's/.*Friend Portal:[[:space:]]*\(https\{0,1\}:\/\/[^[:space:]]*\).*/\1/p' | tail -n 1)"
    probe_line="$(printf '%s\n' "$log_buf" | sed -n 's/.*Public Probe[[:space:]]*:[[:space:]]*\(.*\)/\1/p' | tail -n 1)"
    if [ -n "$admin_url" ]; then
      break
    fi
    sleep 1
    i=$((i + 1))
  done

  echo ""
  echo "================================================================"
  echo "  W-UI Master 安装完成并已启动！(${ARCH_TAG} / ${init_sys})"
  echo "================================================================"
  if [ -n "$admin_url" ]; then
    echo "  管理面板地址 : ${admin_url}"
    [ -n "$user_url" ] && echo "  用户中心地址 : ${user_url}"
    if printf '%s' "$probe_line" | grep -qi "DISABLED"; then
      echo "  公开探针状态 : 已关闭（纯代理模式，可在面板设置或 --with-probe 随时开启）"
    elif [ -n "$probe_line" ]; then
      echo "  公开探针地址 : ${probe_line}"
    fi
    echo "  初始账号密码 : 无默认弱密码 — 首次打开上方「管理面板地址」直接网页创建"
  else
    echo "  服务正在后台初始化中，请稍等 2 秒后执行下方命令查看随机入口地址："
    if [ "$init_sys" = "systemd" ]; then
      echo "    journalctl -u w-ui-master -n 30 --no-pager"
    else
      echo "    tail -n 30 /var/log/w-ui-master.log"
    fi
  fi
  echo "----------------------------------------------------------------"
  if [ "$init_sys" = "systemd" ]; then
    echo "  查看日志 : journalctl -u w-ui-master -n 30 --no-pager"
    echo "  重启服务 : systemctl restart w-ui-master"
  else
    echo "  查看日志 : tail -n 30 /var/log/w-ui-master.log"
    echo "  重启服务 : rc-service w-ui-master restart"
  fi
  echo "================================================================"
}

if [ "$INIT" = systemd ]; then
  cat >"$UNIT_STAGE/next" <<EOF
[Unit]
Description=W-UI Master Control Plane
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
Environment="PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
EnvironmentFile=-/etc/w-ui/master.env
ExecStart=${INSTALL_BIN} --data-dir ${DATA_DIR} --listen ${LISTEN_ADDR}${EXTRA_FLAGS}
Restart=always
RestartSec=3
LimitNOFILE=524288
NoNewPrivileges=false

[Install]
WantedBy=multi-user.target
EOF

elif [ "$INIT" = openrc ]; then
  mkdir -p /var/log
  if command -v supervise-daemon >/dev/null 2>&1; then
    OPENRC_SUPERVISOR='supervisor="supervise-daemon"
respawn_delay=3
respawn_max=0'
  else
    OPENRC_SUPERVISOR='command_background=true'
  fi
  cat >"$UNIT_STAGE/next" <<EOF
#!/sbin/openrc-run
name="W-UI Master Control Plane"
description="W-UI Master Control Plane"
command="${INSTALL_BIN}"
command_args="--data-dir ${DATA_DIR} --listen ${LISTEN_ADDR}${EXTRA_FLAGS}"
${OPENRC_SUPERVISOR}
pidfile="/run/w-ui-master.pid"
output_log="/var/log/w-ui-master.log"
error_log="/var/log/w-ui-master.log"
rc_ulimit="-n 524288"

depend() {
  need net
  after firewall
}
EOF
else
  COMMITTED=yes
  echo "WARNING: Neither systemd nor OpenRC detected; binary installed to ${INSTALL_BIN}." >&2
  echo "Start manually with: ${INSTALL_BIN} --data-dir ${DATA_DIR} --listen ${LISTEN_ADDR}${EXTRA_FLAGS}" >&2
  exit 0
fi

START_EPOCH="$(date +%s)"
activate_service
print_startup_summary "$INIT" "$START_EPOCH"
configure_firewall
