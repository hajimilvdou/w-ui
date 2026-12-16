#!/bin/sh
set -eu

# W-UI Master Universal Multi-Distro One-Click Installer (Debian 11/12/13, Ubuntu 20/22/24, Rocky/Alma/RHEL 9, Fedora, Arch, Alpine)
# Supports:
#   - Zero-arg interactive TTY wizard (`sudo sh install-master.sh` or `sudo bash install-master.sh`)
#   - Unattended CLI flags (`--binary`, `--repo`, `--version`, `--mirror`, `--sha256`, `--standalone`, `--enable-tls`, ...)
#   - Automatic amd64/arm64 architecture detection + curl/wget/auto-dep fetch + SHA256 verification
#   - SELinux Enforcing relabeling (Rocky/Alma/RHEL/Fedora) + auto firewalld/ufw/nftables/iptables port opening
#   - Native systemd + OpenRC (Alpine Linux) service installation
#   - Adaptive runtime GOMEMLIMIT/GOGC (scales cleanly from 256MB-512MB micro VPS up to large hosts)

export PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:${PATH:-}"

BIN_SRC=""
REPO="${WUI_REPO:-hajimilvdou/w-ui}"
VERSION="${WUI_VERSION:-latest}"
MIRROR="${WUI_MIRROR:-}"
SHA256_EXPECT=""
DATA_DIR="/var/lib/w-ui"
LISTEN_ADDR=""
LISTEN_EXPLICIT="false"
HTTPS_ADDR=":443"
HTTP_ADDR=":80"
STANDALONE=""
STANDALONE_EXPLICIT="false"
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
    --listen)          LISTEN_ADDR="$2"; LISTEN_EXPLICIT="true"; shift 2 ;;
    --https-addr)      HTTPS_ADDR="$2"; shift 2 ;;
    --http-addr)       HTTP_ADDR="$2"; shift 2 ;;
    --standalone)      STANDALONE="true"; STANDALONE_EXPLICIT="true"; shift 1 ;;
    --no-standalone|--master-only) STANDALONE="false"; STANDALONE_EXPLICIT="true"; shift 1 ;;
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
  --listen <addr|random> HTTP listen address (default: random unused port on fresh install, keeps existing port on upgrade)
  --standalone           Run Master + embedded local Agent all-in-one (default ON on fresh install)
  --no-standalone        Run pure Master control plane without embedded local Agent (alias: --master-only)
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
  echo "Please run as root (需要管理员权限以写入 /usr/local/bin 并配置 systemd/OpenRC 服务与防火墙)." >&2
  echo "  管道一键安装请将 sudo 放在管道右侧: curl -fsSL <URL> | sudo sh" >&2
  echo "  本地文件安装请执行: sudo sh install-master.sh ..." >&2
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

# --- 随机端口避开已占用端口与 Linux 默认临时端口段 (32768-60999) ---
collect_used_tcp_ports() {
  raw_list=""
  if command -v ss >/dev/null 2>&1; then
    raw_list="$( ss -H -lnt 2>/dev/null || true )"
  elif command -v netstat >/dev/null 2>&1; then
    raw_list="$( netstat -lnt 2>/dev/null || true )"
  fi
  if [ -n "$raw_list" ]; then
    printf '%s\n' "$raw_list" | awk '
      {
        addr = $4
        sub(/.*:/, "", addr)
        if (addr ~ /^[0-9]+$/) printf " %s ", addr
      }
    '
    return 0
  fi
  # M06/F15 fallback: inspect /proc/net/tcp{,6} LISTEN sockets (state 0A) using portable POSIX awk (no GNU-only strtonum!).
  for proc_net in /proc/net/tcp /proc/net/tcp6; do
    [ -r "$proc_net" ] || continue
    awk '
      function hex2dec(h,    i, c, v, n) {
        h = toupper(h)
        v = 0
        for (i = 1; i <= length(h); i++) {
          c = substr(h, i, 1)
          n = index("0123456789ABCDEF", c) - 1
          if (n < 0) return -1
          v = v * 16 + n
        }
        return v
      }
      NR > 1 && $4 == "0A" {
        split($2, parts, ":")
        if (length(parts[2]) > 0) {
          port = hex2dec(parts[2])
          if (port > 0 && port <= 65535) printf " %d ", port
        }
      }
    ' "$proc_net" 2>/dev/null || true
  done
}

pick_random_port() {
  used_ports="$(collect_used_tcp_ports)"
  tries=0
  while [ "$tries" -lt 24 ]; do
    raw=""
    if [ -r /dev/urandom ] && command -v od >/dev/null 2>&1; then
      raw="$(od -An -N2 -tu2 /dev/urandom 2>/dev/null | awk '{print $1}')"
      case "$raw" in
        ""|*[!0-9]*) raw="" ;;
      esac
    fi
    if [ -z "$raw" ]; then
      raw="$(awk -v s="$$" -v t="$tries" 'BEGIN { srand(s + t * 7919); printf "%d", int(rand() * 65536) }')"
    fi
    cand=$((10000 + (raw % 22000)))
    case " ${used_ports} " in
      *" ${cand} "*) tries=$((tries + 1)); continue ;;
    esac
    printf ':%s\n' "$cand"
    return 0
  done
  # M06: Never blindly return an occupied :12889; scan deterministic fallback ports before failing.
  for cand in 12889 12890 12891 12892 18889 22889 28889; do
    case " ${used_ports} " in
      *" ${cand} "*) continue ;;
    esac
    printf ':%s\n' "$cand"
    return 0
  done
  err "无法自动找到空闲面板端口，请使用 --listen :<端口> 手动指定"
  return 1
}

detect_existing_listen() {
  for unit_file in "${SYSTEMD_UNIT_PATH:-/etc/systemd/system/w-ui-master.service}" "${OPENRC_UNIT_PATH:-/etc/init.d/w-ui-master}"; do
    [ -f "$unit_file" ] || continue
    found="$(awk '
      /^[[:space:]]*(ExecStart=|command_args=)/ {
        for (i = 1; i < NF; i++) {
          if ($i == "--listen") {
            v = $(i + 1)
            gsub(/^["\047]|["\047]$/, "", v)
            print v
            exit
          }
        }
      }
    ' "$unit_file" 2>/dev/null || true)"
    if [ -n "$found" ] && norm="$(normalize_listener "$found" 2>/dev/null)"; then
      printf '%s\n' "$norm"
      return 0
    fi
  done
  return 1
}

resolve_default_listen() {
  case "${LISTEN_ADDR:-}" in
    [Rr][Aa][Nn][Dd][Oo][Mm])
      LISTEN_ADDR="$(pick_random_port)"
      return 0
      ;;
  esac
  if [ "${LISTEN_EXPLICIT:-false}" = true ] || [ -n "${LISTEN_ADDR:-}" ]; then
    return 0
  fi
  if existing_listen="$(detect_existing_listen)"; then
    LISTEN_ADDR="$existing_listen"
    return 0
  fi
  if [ -f "${DATA_DIR}/w-ui.db" ]; then
    case " $(collect_used_tcp_ports) " in
      *" 12889 "*) LISTEN_ADDR="$(pick_random_port)" ;;
      *) LISTEN_ADDR=":12889" ;;
    esac
    echo "未读到原监听地址，已为现有数据库选择 $LISTEN_ADDR" >&2
    return 0
  fi
  LISTEN_ADDR="$(pick_random_port)"
}

detect_existing_standalone() {
  for unit_file in "${SYSTEMD_UNIT_PATH:-/etc/systemd/system/w-ui-master.service}" "${OPENRC_UNIT_PATH:-/etc/init.d/w-ui-master}"; do
    [ -f "$unit_file" ] || continue
    found="$(awk '
      /^[[:space:]]*(ExecStart=|command_args=)/ {
        seen = 1
        line = $0
        gsub(/["\047]/, " ", line)
        n = split(line, toks, /[[:space:]]+/)
        for (i = 1; i <= n; i++) {
          if (toks[i] == "--standalone" || toks[i] == "--standalone=true" || toks[i] == "--standalone=1") {
            has_sa = 1
          } else if (toks[i] == "--standalone=false" || toks[i] == "--standalone=0") {
            has_sa = 0
          }
        }
      }
      END {
        if (has_sa) print "true"
        else if (seen) print "false"
      }
    ' "$unit_file" 2>/dev/null || true)"
    if [ "$found" = "true" ] || [ "$found" = "false" ]; then
      printf '%s\n' "$found"
      return 0
    fi
  done
  return 1
}

resolve_default_standalone() {
  if [ "${STANDALONE_EXPLICIT:-false}" = true ] || [ -n "${STANDALONE:-}" ]; then
    return 0
  fi
  if existing_sa="$(detect_existing_standalone)"; then
    STANDALONE="$existing_sa"
    return 0
  fi
  if [ -f "${DATA_DIR}/w-ui.db" ]; then
    STANDALONE="false"
    return 0
  fi
  STANDALONE="true"
}

# --- 防火墙识别、最小开口放行与持久化（不启停未启用防火墙，不破坏已有黑名单/策略） ---
FW_NOTES=""
FW_TARGET_PORTS=""

append_fw_note() {
  FW_NOTES="${FW_NOTES}${FW_NOTES:+
}$1"
}

append_fw_target_port() {
  case ", ${FW_TARGET_PORTS}, " in
    *", $1, "*) ;;
    *) FW_TARGET_PORTS="${FW_TARGET_PORTS:+${FW_TARGET_PORTS}, }$1" ;;
  esac
}

record_fw_manifest() {
  line="$1"
  mf="${FW_MANIFEST_PATH:-/etc/w-ui/firewall-manifest}"
  mf_dir="$(dirname "$mf")"
  [ -d "$mf_dir" ] && [ -w "$mf_dir" ] || return 0
  if [ -f "$mf" ] && grep -Fqx "$line" "$mf" 2>/dev/null; then
    return 0
  fi
  printf '%s\n' "$line" >>"$mf" 2>/dev/null || true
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

nftables_service_active() {
  if [ -n "${NFTABLES_SERVICE_ACTIVE:-}" ]; then
    [ "$NFTABLES_SERVICE_ACTIVE" = yes ]
    return $?
  fi
  if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet nftables >/dev/null 2>&1; then
    return 0
  fi
  if command -v rc-service >/dev/null 2>&1 && rc-service nftables status >/dev/null 2>&1; then
    return 0
  fi
  return 1
}

NFT_AWK_LIB='
  function is_allow_port(s) {
    if (s ~ /(^|[[:space:]])(saddr|iif[[:space:]]+"lo"|iifname[[:space:]]+"lo"|!=)/) return 0
    if (s !~ /(^|[[:space:]])accept([[:space:];]|$)/) return 0
    if (s ~ ("tcp[[:space:]]+dport[[:space:]]+" port "([[:space:];]|$)")) return 1
    if (s ~ ("tcp[[:space:]]+dport[[:space:]]+\\{[^}]*[[:space:],{]" port "[[:space:],}][^}]*\\}")) return 1
    return 0
  }
  function is_catchall(s, t) {
    t = s
    sub(/^[[:space:]]+/, "", t)
    sub(/#.*$/, "", t)
    sub(/[[:space:]]+$/, "", t)
    sub(/^counter([[:space:]]+packets[[:space:]]+[0-9]+[[:space:]]+bytes[[:space:]]+[0-9]+)?[[:space:]]+/, "", t)
    sub(/^(iif|iifname)[[:space:]]*!=[[:space:]]*"lo"[[:space:]]+/, "", t)
    sub(/^(meta[[:space:]]+l4proto|ip[[:space:]]+protocol)[[:space:]]+tcp[[:space:]]+/, "", t)
    return (t ~ /^(drop|reject)([[:space:];]|$)/)
  }
  function count_char(s, ch,   i, n) {
    n = 0
    for (i = 1; i <= length(s); i++) if (substr(s, i, 1) == ch) n++
    return n
  }
  function parse_table_hdr(code, out,   tmp_l, n, parts) {
    tmp_l = code
    sub(/^[[:space:]]*table[[:space:]]+/, "", tmp_l)
    sub(/\{.*/, "", tmp_l)
    sub(/[[:space:]]+$/, "", tmp_l)
    n = split(tmp_l, parts, /[[:space:]]+/)
    out[1] = (n == 2) ? parts[1] : "ip"
    out[2] = (n == 2) ? parts[2] : parts[1]
  }
  function parse_chain_name(code,   tmp_l) {
    tmp_l = code
    sub(/^[[:space:]]*chain[[:space:]]+/, "", tmp_l)
    sub(/\{.*/, "", tmp_l)
    sub(/[[:space:]]+$/, "", tmp_l)
    return tmp_l
  }
'

persist_nft_rule() {
  p_fam="$1"
  p_tbl="$2"
  p_chn="$3"
  p_port="$4"
  for conf in ${NFT_CONF_PATHS:-/etc/nftables.conf /etc/nftables.nft /etc/sysconfig/nftables.conf}; do
    [ -f "$conf" ] || continue
    tmp="$(mktemp "${conf}.wui.XXXXXXXX" 2>/dev/null || true)"
    [ -n "$tmp" ] || continue
    rc=0
    awk -v fam="$p_fam" -v tbl="$p_tbl" -v chn="$p_chn" -v port="$p_port" "$NFT_AWK_LIB"'
      BEGIN { in_tbl = 0; t_depth = 0; in_chn = 0; c_depth = 0; already = 0; inserted = 0; indent = "        " }
      {
        line = $0
        code = line
        sub(/#.*$/, "", code)
        opens = count_char(code, "{")
        closes = count_char(code, "}")

        if (!in_tbl && code ~ /^[[:space:]]*table[[:space:]]+/) {
          parse_table_hdr(code, hdr)
          if (hdr[1] == fam && hdr[2] == tbl && opens > closes) {
            in_tbl = 1
            t_depth = opens - closes
          }
          print line
          next
        }

        if (in_tbl && !in_chn) {
          if (t_depth == 1 && code ~ /^[[:space:]]*chain[[:space:]]+/ && opens > closes && parse_chain_name(code) == chn) {
            in_chn = 1
            c_depth = opens - closes
            t_depth += opens - closes
            print line
            next
          }
          t_depth += opens - closes
          if (t_depth <= 0) { in_tbl = 0; t_depth = 0 }
          print line
          next
        }

        if (in_chn) {
          if (c_depth == 1) {
            if (match(line, /^[[:space:]]+/) && line !~ /^[[:space:]]*\}/) {
              indent = substr(line, RSTART, RLENGTH)
            }
            if (!inserted && !already && is_allow_port(code)) {
              already = 1
            }
            if (!inserted && !already && is_catchall(code)) {
              print indent "tcp dport " port " accept comment \"w-ui-master\""
              inserted = 1
            }
          }
          next_c = c_depth + opens - closes
          if (c_depth == 1 && next_c <= 0 && !inserted && !already && code ~ /^[[:space:]]*\}/) {
            print indent "tcp dport " port " accept comment \"w-ui-master\""
            inserted = 1
          }
          print line
          c_depth = next_c
          t_depth += opens - closes
          if (c_depth <= 0) { in_chn = 0; c_depth = 0 }
          if (t_depth <= 0) { in_tbl = 0; t_depth = 0 }
          next
        }

        print line
      }
      END {
        if (already) exit 3
        if (inserted) exit 0
        exit 2
      }
    ' "$conf" >"$tmp" || rc=$?
    if [ "$rc" -eq 3 ]; then
      rm -f "$tmp"
      printf '%s\n' "$conf"
      return 0
    fi
    if [ "$rc" -eq 0 ] && [ -s "$tmp" ]; then
      if nft -c -f "$tmp" >/dev/null 2>&1; then
        chmod --reference="$conf" "$tmp" 2>/dev/null || chmod 0644 "$tmp"
        if mv -f "$tmp" "$conf"; then
          printf '%s\n' "$conf"
          return 0
        fi
      fi
    fi
    rm -f "$tmp"
  done
  return 1
}

open_nft_port() {
  port="$1"
  nft_acted=no
  nft_changed=no
  nft_failed=no
  nft_persisted=yes
  nft_conf_used=""

  command -v nft >/dev/null 2>&1 || return 0
  ruleset="$( nft -a list ruleset 2>/dev/null || true )"
  [ -n "$ruleset" ] || return 0

  has_ipt=0
  if command -v iptables >/dev/null 2>&1; then has_ipt=1; fi
  nft_svc=0
  if nftables_service_active; then nft_svc=1; fi

  targets="$(printf '%s\n' "$ruleset" | awk -v port="$port" -v has_ipt="$has_ipt" -v nft_svc="$nft_svc" "$NFT_AWK_LIB"'
    {
      line = $0
      code = line
      sub(/#.*$/, "", code)
      opens = count_char(code, "{")
      closes = count_char(code, "}")

      if (!in_tbl && code ~ /^[[:space:]]*table[[:space:]]+/) {
        parse_table_hdr(code, hdr)
        cur_fam = hdr[1]; cur_tbl = hdr[2]
        if (opens > closes) { in_tbl = 1; t_depth = opens - closes }
        next
      }
      if (in_tbl && !in_chn) {
        if (t_depth == 1 && code ~ /^[[:space:]]*chain[[:space:]]+/ && opens > closes) {
          cur_chn = parse_chain_name(code)
          in_chn = 1; c_depth = opens - closes
          is_input = 0; is_drop = 0; already = 0; catch_h = "-"
        }
        t_depth += opens - closes
        if (t_depth <= 0) { in_tbl = 0; t_depth = 0 }
        next
      }
      if (in_chn) {
        if (c_depth == 1) {
          if (code ~ /type[[:space:]]+filter[[:space:]]+hook[[:space:]]+input([[:space:];]|$)/) {
            is_input = 1
            if (code ~ /policy[[:space:]]+drop([[:space:];]|$)/) is_drop = 1
          } else if (catch_h == "-") {
            if (!already && is_allow_port(code)) {
              already = 1
            } else if (is_catchall(code)) {
              if (match(line, /#[[:space:]]*handle[[:space:]]+[0-9]+/)) {
                h = substr(line, RSTART, RLENGTH)
                sub(/^#[[:space:]]*handle[[:space:]]+/, "", h)
                catch_h = h
              } else {
                catch_h = "0"
              }
            }
          }
        }
        c_depth += opens - closes
        t_depth += opens - closes
        if (c_depth <= 0) {
          skip_compat = (has_ipt == 1 && nft_svc == 0 && (cur_fam == "ip" || cur_fam == "ip6") && cur_tbl == "filter" && cur_chn == "INPUT")
          if (is_input && (is_drop || catch_h != "-") && !skip_compat) {
            print cur_fam, cur_tbl, cur_chn, already, catch_h
          }
          in_chn = 0; c_depth = 0
        }
        if (t_depth <= 0) { in_tbl = 0; t_depth = 0 }
      }
    }
  ')"
  [ -n "$targets" ] || return 0

  nft_acted=yes
  while IFS=' ' read -r fam tbl chn already catch_h; do
    [ -n "$fam" ] || continue
    if [ "$already" = 1 ]; then
      continue
    fi
    added=no
    if [ "$catch_h" != "-" ] && [ "$catch_h" != "0" ]; then
      if nft insert rule "$fam" "$tbl" "$chn" position "$catch_h" tcp dport "$port" accept comment '"w-ui-master"' >/dev/null 2>&1 ||
         nft insert rule "$fam" "$tbl" "$chn" position "$catch_h" tcp dport "$port" accept >/dev/null 2>&1; then
        added=yes
      fi
    else
      if nft add rule "$fam" "$tbl" "$chn" tcp dport "$port" accept comment '"w-ui-master"' >/dev/null 2>&1 ||
         nft add rule "$fam" "$tbl" "$chn" tcp dport "$port" accept >/dev/null 2>&1; then
        added=yes
      fi
    fi
    if [ "$added" = yes ]; then
      nft_changed=yes
      if saved_conf="$(persist_nft_rule "$fam" "$tbl" "$chn" "$port")"; then
        nft_conf_used="$saved_conf"
      else
        nft_persisted=no
      fi
    else
      nft_failed=yes
    fi
  done <<EOF
$targets
EOF
}

inspect_iptables_input() {
  ipt_rules="$1"
  ipt_port="$2"
  printf '%s\n' "$ipt_rules" | awk -v port="$ipt_port" '
    function is_allow_port(s) {
      if (s !~ /(^|[[:space:]])-p[[:space:]]+tcp([[:space:]]|$)/) return 0
      if (s !~ /(^|[[:space:]])-j[[:space:]]+ACCEPT([[:space:]]|$)/) return 0
      if (s ~ /(^|[[:space:]])(!?[[:space:]]*-s[[:space:]]+|![[:space:]]*-p[[:space:]]|-i[[:space:]]+lo([[:space:]]|$))/) return 0
      if (s ~ ("(^|[[:space:]])--dport[[:space:]]+" port "([[:space:]]|$)")) return 1
      if (s ~ ("(^|[[:space:]])--dports[[:space:]]+([^[:space:]]*,)?" port "(,[^[:space:]]*)?([[:space:]]|$)")) return 1
      return 0
    }
    function is_catchall(s, r) {
      if (s !~ /(^|[[:space:]])-j[[:space:]]+(DROP|REJECT)([[:space:]]|$)/) return 0
      r = s
      sub(/^-A[[:space:]]+INPUT[[:space:]]+/, "", r)
      sub(/[[:space:]]*-j[[:space:]]+(DROP|REJECT).*$/, "", r)
      gsub(/-m[[:space:]]+comment([[:space:]]+--comment[[:space:]]+("[^"]*"|[^[:space:]]+))?/, "", r)
      gsub(/![[:space:]]+-i[[:space:]]+lo([[:space:]]|$)/, " ", r)
      gsub(/(^|[[:space:]])-p[[:space:]]+tcp([[:space:]]|$)/, " ", r)
      gsub(/(^|[[:space:]])-m[[:space:]]+tcp([[:space:]]|$)/, " ", r)
      gsub(/[[:space:]]+/, "", r)
      return (r == "")
    }
    BEGIN { policy = "ACCEPT"; idx = 0; already = 0; catch_pos = 0 }
    /^-P[[:space:]]+INPUT[[:space:]]+/ { policy = $3; next }
    /^-A[[:space:]]+INPUT[[:space:]]+/ {
      idx++
      if (catch_pos == 0) {
        if (!already && is_allow_port($0)) {
          already = 1
        } else if (is_catchall($0)) {
          catch_pos = idx
        }
      }
    }
    END { print policy, already, catch_pos }
  '
}

run_ipt_family() {
  fam="$1"
  shift
  if [ "$fam" = v4 ]; then
    iptables "$@"
  else
    ip6tables "$@"
  fi
}

apply_iptables_family() {
  fam="$1"
  port="$2"
  fam_acted=no
  fam_changed=no
  fam_failed=no

  if [ "$fam" = v4 ]; then
    command -v iptables >/dev/null 2>&1 || return 0
  else
    command -v ip6tables >/dev/null 2>&1 || return 0
  fi
  rules="$(run_ipt_family "$fam" -S INPUT 2>/dev/null || true)"
  [ -n "$rules" ] || return 0

  IFS=' ' read -r pol already catch_pos <<EOF
$(inspect_iptables_input "$rules" "$port")
EOF
  if [ "$pol" = ACCEPT ] && [ "$catch_pos" -eq 0 ]; then
    return 0
  fi
  fam_acted=yes
  if [ "$already" -eq 1 ]; then
    return 0
  fi

  if [ "$catch_pos" -gt 0 ]; then
    if run_ipt_family "$fam" -I INPUT "$catch_pos" -p tcp --dport "$port" -m comment --comment w-ui-master -j ACCEPT >/dev/null 2>&1 ||
       run_ipt_family "$fam" -I INPUT "$catch_pos" -p tcp --dport "$port" -j ACCEPT >/dev/null 2>&1; then
      fam_changed=yes
    else
      fam_failed=yes
    fi
  else
    if run_ipt_family "$fam" -A INPUT -p tcp --dport "$port" -m comment --comment w-ui-master -j ACCEPT >/dev/null 2>&1 ||
       run_ipt_family "$fam" -A INPUT -p tcp --dport "$port" -j ACCEPT >/dev/null 2>&1; then
      fam_changed=yes
    else
      fam_failed=yes
    fi
  fi
}

save_ipt_file() {
  fam="$1"
  paths="$2"
  if [ "$fam" = v4 ]; then
    command -v iptables-save >/dev/null 2>&1 || return 1
  else
    command -v ip6tables-save >/dev/null 2>&1 || return 1
  fi
  for f in $paths; do
    [ -f "$f" ] || continue
    tmp="$(mktemp "${f}.wui.XXXXXXXX" 2>/dev/null || true)"
    [ -n "$tmp" ] || continue
    ok=no
    if [ "$fam" = v4 ]; then
      if iptables-save >"$tmp" 2>/dev/null && [ -s "$tmp" ]; then ok=yes; fi
    else
      if ip6tables-save >"$tmp" 2>/dev/null && [ -s "$tmp" ]; then ok=yes; fi
    fi
    if [ "$ok" = yes ]; then
      chmod --reference="$f" "$tmp" 2>/dev/null || chmod 0600 "$tmp"
      if mv -f "$tmp" "$f"; then
        printf '%s\n' "$f"
        return 0
      fi
    fi
    rm -f "$tmp"
  done
  return 1
}

persist_iptables_rules() {
  need4="$1"
  need6="$2"
  if command -v netfilter-persistent >/dev/null 2>&1; then
    if netfilter-persistent save >/dev/null 2>&1; then
      printf '%s\n' "netfilter-persistent"
      return 0
    fi
  fi
  if [ "${INIT:-}" = openrc ] && [ -x /etc/init.d/iptables ]; then
    ok=1
    if [ "$need4" = yes ]; then /etc/init.d/iptables save >/dev/null 2>&1 || ok=0; fi
    if [ "$need6" = yes ]; then
      if [ -x /etc/init.d/ip6tables ]; then
        /etc/init.d/ip6tables save >/dev/null 2>&1 || ok=0
      else
        ok=0
      fi
    fi
    if [ "$ok" = 1 ]; then
      printf '%s\n' "openrc-iptables"
      return 0
    fi
  fi

  saved4=yes
  saved6=yes
  saved_desc=""
  if [ "$need4" = yes ]; then
    saved4=no
    if f4="$(save_ipt_file v4 "${IPTABLES_V4_PATHS:-/etc/iptables/rules.v4 /etc/sysconfig/iptables /etc/iptables/iptables.rules}")"; then
      saved4=yes
      saved_desc="$f4"
    fi
  fi
  if [ "$need6" = yes ]; then
    saved6=no
    if f6="$(save_ipt_file v6 "${IPTABLES_V6_PATHS:-/etc/iptables/rules.v6 /etc/sysconfig/ip6tables /etc/iptables/ip6tables.rules}")"; then
      saved6=yes
      saved_desc="${saved_desc:+${saved_desc}, }$f6"
    fi
  fi
  if [ "$saved4" = yes ] && [ "$saved6" = yes ] && [ -n "$saved_desc" ]; then
    printf '%s\n' "$saved_desc"
    return 0
  fi
  return 1
}

open_firewall_port() {
  host="${1%:*}"
  case "$host" in
    ""|0.0.0.0|'[::]') ;;
    *)
      echo "已指定监听主机，跳过全局放行 $1，请按需配置防火墙" >&2
      append_fw_note "跳过 ${1}（非通配监听，请按需自行放行）"
      return 0
      ;;
  esac
  port="${1##*:}"
  if ! printf '%s\n' "$listeners" | awk -v p=":$port" '
    ($4 == "*" p || $4 == "0.0.0.0" p || $4 == "[::]" p || $4 == "::" p) &&
    (/\("w-ui-master",/ || $7 ~ /^[0-9]+\/w-ui-master$/) { found=1 }
    END { exit !found }
  '; then
    echo "未确认主控监听 $port/tcp，跳过自动放行" >&2
    append_fw_note "跳过 ${port}/tcp（未确认主控监听）"
    return 0
  fi
  append_fw_target_port "${port}/tcp"

  if [ "$firewall" = firewalld ]; then
    fw_rt_existed=no
    fw_perm_existed=no
    if firewall-cmd --list-ports 2>/dev/null | grep -Eq "(^|[[:space:]])${port}/tcp([[:space:]]|$)"; then
      fw_rt_existed=yes
    fi
    if firewall-cmd --permanent --list-ports 2>/dev/null | grep -Eq "(^|[[:space:]])${port}/tcp([[:space:]]|$)"; then
      fw_perm_existed=yes
    fi
    # --- 分别写入并分别记账运行时与永久规则，避免全局 reload 清掉其他临时规则或卸载误撤既有规则 (B10) ---
    rt_ok=no
    perm_ok=no
    if [ "$fw_rt_existed" = yes ] || firewall-cmd --add-port="${port}/tcp" >/dev/null 2>&1; then
      rt_ok=yes
      if [ "$fw_rt_existed" = no ]; then
        record_fw_manifest "firewalld|tcp|${port}|runtime_added"
      fi
    fi
    if [ "$fw_perm_existed" = yes ] || firewall-cmd --permanent --add-port="${port}/tcp" >/dev/null 2>&1; then
      perm_ok=yes
      if [ "$fw_perm_existed" = no ]; then
        record_fw_manifest "firewalld|tcp|${port}|permanent_added"
      fi
    fi
    if [ "$rt_ok" = yes ] && [ "$perm_ok" = yes ]; then
      echo "Firewalld: allowed ${port}/tcp"
      append_fw_note "Firewalld 已放行 ${port}/tcp（运行时 + 永久规则）"
      return 0
    fi
    echo "$firewall 未能完整放行 $port/tcp，请检查防火墙规则" >&2
    append_fw_note "Firewalld 未能完整放行 ${port}/tcp，请手动检查"
    return 0
  fi

  if [ "$firewall" = ufw ]; then
    ufw_existed=no
    if ufw status 2>/dev/null | grep -Eq "^${port}/tcp[[:space:]]+ALLOW"; then
      ufw_existed=yes
    fi
    if ufw allow "${port}/tcp" >/dev/null 2>&1; then
      if [ "$ufw_existed" = no ]; then
        record_fw_manifest "ufw|tcp|${port}|added"
      fi
      echo "UFW: allowed ${port}/tcp"
      append_fw_note "UFW 已放行 ${port}/tcp（运行时 + 永久规则）"
      return 0
    fi
    echo "$firewall 未能完整放行 $port/tcp，请检查防火墙规则" >&2
    append_fw_note "UFW 未能完整放行 ${port}/tcp，请手动检查"
    return 0
  fi

  # --- 未启用 firewalld/UFW 时，按实际拦截规则对原生 nftables 与 iptables/ip6tables 精准开口 ---
  any_acted=no
  open_nft_port "$port"
  if [ "$nft_acted" = yes ]; then
    any_acted=yes
    if [ "$nft_failed" = yes ]; then
      echo "nftables 未能完整放行 $port/tcp，请检查防火墙规则" >&2
      append_fw_note "nftables 未能完整放行 ${port}/tcp，请手动检查"
    elif [ "$nft_changed" = no ]; then
      echo "nftables: already allowed ${port}/tcp"
      append_fw_note "nftables 已存在 ${port}/tcp 放行规则（保持原状）"
    elif [ "$nft_persisted" = yes ] && [ -n "$nft_conf_used" ]; then
      record_fw_manifest "nft|tcp|${port}|added|${nft_conf_used}"
      echo "nftables: allowed ${port}/tcp (persisted to ${nft_conf_used})"
      append_fw_note "nftables 已放行 ${port}/tcp（运行时 + 已写入 ${nft_conf_used}）"
    else
      record_fw_manifest "nft|tcp|${port}|added"
      echo "nftables: allowed ${port}/tcp (runtime only; please persist manually)" >&2
      append_fw_note "nftables 已临时放行 ${port}/tcp（重启后需按本机配置持久化）"
    fi
  fi

  ipt4_acted=no; ipt4_changed=no; ipt4_failed=no
  ipt6_acted=no; ipt6_changed=no; ipt6_failed=no
  apply_iptables_family v4 "$port"
  ipt4_acted="$fam_acted"; ipt4_changed="$fam_changed"; ipt4_failed="$fam_failed"
  if [ "$host" != "0.0.0.0" ]; then
    apply_iptables_family v6 "$port"
    ipt6_acted="$fam_acted"; ipt6_changed="$fam_changed"; ipt6_failed="$fam_failed"
  fi
  if [ "$ipt4_acted" = yes ] || [ "$ipt6_acted" = yes ]; then
    any_acted=yes
    if [ "$ipt4_failed" = yes ] || [ "$ipt6_failed" = yes ]; then
      echo "iptables 未能完整放行 $port/tcp，请检查防火墙规则" >&2
      append_fw_note "iptables 未能完整放行 ${port}/tcp，请手动检查"
    elif [ "$ipt4_changed" = no ] && [ "$ipt6_changed" = no ]; then
      echo "iptables: already allowed ${port}/tcp"
      append_fw_note "iptables 已存在 ${port}/tcp 放行规则（保持原状）"
    else
      if saved_via="$(persist_iptables_rules "$ipt4_changed" "$ipt6_changed")"; then
        echo "iptables: allowed ${port}/tcp (persisted via ${saved_via})"
        append_fw_note "iptables 已放行 ${port}/tcp（运行时 + 已通过 ${saved_via} 持久化）"
      else
        echo "iptables: allowed ${port}/tcp (runtime only; please persist manually)" >&2
        append_fw_note "iptables 已临时放行 ${port}/tcp（未检测到持久化服务，重启前请保存规则）"
      fi
    fi
  fi

  if [ "$any_acted" = no ]; then
    append_fw_note "未检测到拦截 ${port}/tcp 的本机防火墙规则（无需改动）"
  fi
}

configure_firewall() {
  FW_NOTES=""
  FW_TARGET_PORTS=""
  if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
    firewall=firewalld
  elif command -v ufw >/dev/null 2>&1 && LC_ALL=C ufw status 2>/dev/null | grep -qi "status: active"; then
    firewall=ufw
  else
    firewall=native
  fi
  if ! listeners="$(master_listeners)"; then
    echo "无法获取监听信息，跳过自动放行，请检查防火墙规则" >&2
    append_fw_note "无法获取监听信息，跳过自动放行（请确认已放行 ${LISTEN_ADDR##*:}/tcp）"
    case "${LISTEN_ADDR%:*}" in
      ""|0.0.0.0|'[::]') append_fw_target_port "${LISTEN_ADDR##*:}/tcp" ;;
    esac
    return 0
  fi
  open_firewall_port "$LISTEN_ADDR"
  if [ "$ENABLE_TLS" = true ]; then
    open_firewall_port "$HTTPS_ADDR"
    if [ "${HTTPS_ADDR##*:}" = 443 ]; then open_firewall_port "$HTTP_ADDR"; fi
  fi
}

resolve_default_listen
resolve_default_standalone

# --- 首次交互安装只选用途。升级与高级选项沿用原来的逐项设置 ---
choose_first_install() {
  printf '1) 单机使用，主控同时提供线路（默认）\n2) 只安装主控，后续添加远程服务器\n3) 自定义安装\n'
  printf '管理端口 %s，数据目录 %s。默认不启用公开探针和内置 HTTPS。\n' "$LISTEN_ADDR" "$DATA_DIR"
  printf '选择安装方式 [1/2/3]：'
  read -r profile || return 1
  case "$profile" in
    ""|1) STANDALONE=true ;;
    2) STANDALONE=false ;;
    3) custom_install=true ;;
    *) echo "请输入 1、2 或 3，已取消安装。" >&2; return 1 ;;
  esac
}

customize_install() {
  printf "监听端口地址 [默认 %s，可直接回车或输入具体端口/random]: " "$LISTEN_ADDR"
  read -r in_listen || true
  if [ -n "${in_listen:-}" ]; then
    LISTEN_ADDR="$in_listen"
    LISTEN_EXPLICIT="true"
    resolve_default_listen
  fi

  printf "数据持久化目录 [默认 /var/lib/w-ui]: "
  read -r in_data || true
  [ -n "${in_data:-}" ] && DATA_DIR="$in_data"

  if [ "$STANDALONE" = "true" ]; then
    printf "是否开启单机一体模式 (--standalone，本机同时充当节点)? [Y/n]: "
    read -r in_sa || true
    in_sa_l="$(lower_str "${in_sa:-}")"
    if [ "$in_sa_l" = "n" ] || [ "$in_sa_l" = "no" ]; then
      STANDALONE="false"
    else
      STANDALONE="true"
    fi
  else
    printf "是否开启单机一体模式 (--standalone，本机同时充当节点)? [y/N]: "
    read -r in_sa || true
    in_sa_l="$(lower_str "${in_sa:-}")"
    if [ "$in_sa_l" = "y" ] || [ "$in_sa_l" = "yes" ]; then
      STANDALONE="true"
    else
      STANDALONE="false"
    fi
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
}

# Zero-arg interactive TTY wizard
if [ "${ARG_COUNT:-1}" -eq 0 ] && [ "${NON_INTERACTIVE:-false}" != "true" ] && [ -t 0 ]; then
  echo "W-UI 主控安装 (${ARCH_TAG})"
  custom_install=true
  if [ ! -f "$DATA_DIR/w-ui.db" ] && [ ! -x /usr/local/bin/w-ui-master ] && [ -z "${existing_sa:-}" ]; then
    custom_install=false
    choose_first_install || exit 1
  fi
  if [ "$custom_install" = true ]; then
    customize_install
  fi
fi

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

collect_startup_summary() {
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
}

print_startup_summary() {
  init_sys="$1"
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
    echo "  首次使用请打开管理面板创建主管理员，再选「自己用」「多人使用」或迁入备份。"
  else
    echo "  服务正在后台初始化中，请稍等 2 秒后执行下方命令查看随机入口地址："
    if [ "$init_sys" = "systemd" ]; then
      echo "    journalctl -u w-ui-master -n 30 --no-pager"
    else
      echo "    tail -n 30 /var/log/w-ui-master.log"
    fi
  fi
  echo "  本机节点启动参数 --standalone=$STANDALONE（面板已保存的设置优先，最终选择见主控日志）"
  if [ -n "${FW_NOTES:-}" ]; then
    first_fw=1
    while IFS= read -r fw_line; do
      [ -n "$fw_line" ] || continue
      if [ "$first_fw" -eq 1 ]; then
        echo "  本机防火墙   : ${fw_line}"
        first_fw=0
      else
        echo "                 ${fw_line}"
      fi
    done <<EOF
$FW_NOTES
EOF
  fi
  if [ -n "${FW_TARGET_PORTS:-}" ]; then
    echo "  云安全组提醒 : 若使用云服务器，请在控制台安全组放行 TCP: ${FW_TARGET_PORTS}"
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
Environment="HOME=/root"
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
collect_startup_summary "$INIT" "$START_EPOCH"
configure_firewall
print_startup_summary "$INIT"
