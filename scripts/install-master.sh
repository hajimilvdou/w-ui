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

extract_port() {
  printf '%s' "$1" | sed -n 's/.*:\([0-9][0-9]*\)$/\1/p'
}

open_firewall_port() {
  port="$1"
  [ -z "$port" ] && return 0
  if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
    firewall-cmd --permanent --add-port="${port}/tcp" >/dev/null 2>&1 || true
    firewall-cmd --reload >/dev/null 2>&1 || true
    echo "Firewalld: allowed ${port}/tcp"
  elif command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -qi "status: active"; then
    ufw allow "${port}/tcp" >/dev/null 2>&1 || true
    echo "UFW: allowed ${port}/tcp"
  fi
}

INSTALL_BIN="/usr/local/bin/w-ui-master"
mkdir -p "$DATA_DIR" /etc/w-ui /usr/local/bin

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
  asset="w-ui-master-linux-${ARCH_TAG}"
  if [ "$ver" = "latest" ]; then
    base_url="https://github.com/${repo}/releases/latest/download"
  else
    base_url="https://github.com/${repo}/releases/download/${ver}"
  fi
  dl_url="${MIRROR}${base_url}/${asset}"
  sums_url="${MIRROR}${base_url}/SHA256SUMS"

  echo "Downloading ${asset} from ${dl_url} ..."
  download_file "$dl_url" "${INSTALL_BIN}.new"

  if [ -z "$SHA256_EXPECT" ]; then
    sums_tmp="$(mktemp)"
    if download_file "$sums_url" "$sums_tmp" 2>/dev/null; then
      SHA256_EXPECT="$(grep -E "[[:space:]]${asset}$" "$sums_tmp" | awk '{print $1}' | head -n 1 || true)"
    fi
    rm -f "$sums_tmp"
  fi
  if ! verify_sha256 "${INSTALL_BIN}.new" "$SHA256_EXPECT"; then
    rm -f "${INSTALL_BIN}.new"
    exit 1
  fi
}

if [ -n "$BIN_SRC" ]; then
  case "$BIN_SRC" in
    http://*|https://*)
      echo "Downloading w-ui-master (${ARCH_TAG}) from ${BIN_SRC} ..."
      download_file "$BIN_SRC" "${INSTALL_BIN}.new"
      if ! verify_sha256 "${INSTALL_BIN}.new" "$SHA256_EXPECT"; then
        rm -f "${INSTALL_BIN}.new"
        exit 1
      fi
      ;;
    *)
      cp "$BIN_SRC" "${INSTALL_BIN}.new"
      if [ -n "$SHA256_EXPECT" ] && ! verify_sha256 "${INSTALL_BIN}.new" "$SHA256_EXPECT"; then
        rm -f "${INSTALL_BIN}.new"
        exit 1
      fi
      ;;
  esac
  chmod +x "${INSTALL_BIN}.new"
  mv -f "${INSTALL_BIN}.new" "$INSTALL_BIN"
  restore_selinux "$INSTALL_BIN"
elif [ -n "$REPO" ]; then
  fetch_from_github_release "$REPO" "$VERSION"
  chmod +x "${INSTALL_BIN}.new"
  mv -f "${INSTALL_BIN}.new" "$INSTALL_BIN"
  restore_selinux "$INSTALL_BIN"
elif [ ! -x "$INSTALL_BIN" ]; then
  echo "ERROR: Pass --binary <path-or-url> or --repo <owner/repo> on first install." >&2
  exit 1
fi

apply_probe_mode() {
  if [ "$PROBE_MODE" = "purge" ]; then
    "$INSTALL_BIN" --data-dir "$DATA_DIR" --purge-probe
  else
    "$INSTALL_BIN" --data-dir "$DATA_DIR" --set-probe "$PROBE_MODE"
  fi
}

# Apply optional Probe module mode (default is OFF on fresh install; panel UI toggle persists across restarts).
if [ -n "$PROBE_MODE" ]; then
  STOPPED_INIT=""
  if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    if systemctl is-active --quiet w-ui-master.service 2>/dev/null; then
      systemctl stop w-ui-master.service
      STOPPED_INIT="systemd"
    fi
  elif command -v rc-service >/dev/null 2>&1 && [ -d /etc/init.d ]; then
    if rc-service w-ui-master status >/dev/null 2>&1; then
      rc-service w-ui-master stop
      STOPPED_INIT="openrc"
    fi
  fi

  PROBE_RC=0
  apply_probe_mode || PROBE_RC=$?
  if [ "$PROBE_RC" -ne 0 ]; then
    if [ "$STOPPED_INIT" = "systemd" ]; then
      systemctl start w-ui-master.service || true
    elif [ "$STOPPED_INIT" = "openrc" ]; then
      rc-service w-ui-master start || true
    fi
    exit "$PROBE_RC"
  fi
fi

EXTRA_FLAGS=""
if [ "$STANDALONE" = "true" ]; then
  EXTRA_FLAGS="${EXTRA_FLAGS} --standalone"
fi
if [ "$ENABLE_TLS" = "true" ]; then
  EXTRA_FLAGS="${EXTRA_FLAGS} --enable-tls --https-addr ${HTTPS_ADDR} --http-addr ${HTTP_ADDR}"
fi

# Open panel HTTP (and optional HTTPS/ACME) port on active local firewalld/ufw.
open_firewall_port "$(extract_port "$LISTEN_ADDR")"
if [ "$ENABLE_TLS" = "true" ]; then
  open_firewall_port "$(extract_port "$HTTPS_ADDR")"
  open_firewall_port "$(extract_port "$HTTP_ADDR")"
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

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  cat >/etc/systemd/system/w-ui-master.service <<EOF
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

  START_EPOCH="$(date +%s)"
  systemctl daemon-reload
  systemctl enable w-ui-master.service
  systemctl restart w-ui-master.service
  print_startup_summary "systemd" "$START_EPOCH"
elif command -v rc-service >/dev/null 2>&1 && [ -d /etc/init.d ]; then
  mkdir -p /var/log
  if command -v supervise-daemon >/dev/null 2>&1; then
    OPENRC_SUPERVISOR='supervisor="supervise-daemon"
respawn_delay=3
respawn_max=0'
  else
    OPENRC_SUPERVISOR='command_background=true'
  fi
  cat >/etc/init.d/w-ui-master <<EOF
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
  chmod +x /etc/init.d/w-ui-master
  START_EPOCH="$(date +%s)"
  rc-update add w-ui-master default >/dev/null 2>&1 || true
  rc-service w-ui-master restart
  print_startup_summary "openrc" "$START_EPOCH"
else
  echo "WARNING: Neither systemd nor OpenRC detected; binary installed to ${INSTALL_BIN}." >&2
  echo "Start manually with: ${INSTALL_BIN} --data-dir ${DATA_DIR} --listen ${LISTEN_ADDR}${EXTRA_FLAGS}" >&2
fi
