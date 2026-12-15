#!/bin/sh
set -eu

# W-UI Safe Complete Uninstaller (Master / Agent / TCP Brutal / TC eBPF / TCPFit / Firewall)
# Safety guarantees (A01 / F01 / F02 / F03 / F09):
#   1. Read-only pre-flight validates canonical paths, component-by-component non-symlink safety,
#      role ownership, and builds an exact per-file plan BEFORE any side effect.
#   2. Never enters symlink subdirectories (certs/backups/logs/local-agent/snapshot.json.nodes)
#      and never matches generic third-party filenames (e.g. panel-*.key, xray.json, geoip.dat).
#   3. Matches REAL Agent persistence layout (agent_auth.json, snapshot.json{,.pending,.owner},
#      pending_traffic.json{,.retry}, firstpkt-owner.json, snapshot.json.nodes/<64-hex>/*),
#      with --keep-data, --keep-identity, and --keep-pending-traffic options.
#   4. Separates role permission from host-resource ownership: NEVER uninstalls host-level TCP
#      Brutal unless a verified W-UI install exists, no other W-UI role/container remains,
#      --keep-data is NOT set, AND /etc/w-ui/brutal_profile.json proves managed_by="w-ui" & !pre_existing.
#   5. Recovery markers (tcpfit-swap-owned) are deleted EXCLUSIVELY by swap cleanup after verified
#      swapoff; un-revoked/unreachable firewall manifest entries are ALWAYS preserved for retry.

MODE="all" # all | master | agent
CUSTOM_DATA_DIR=""
KEEP_DATA="false"
KEEP_IDENTITY="false"
KEEP_PENDING_TRAFFIC="false"
ASSUME_YES="false"
DRY_RUN="false"

# Overridable paths for hermetic offline sandbox testing (production defaults are standard Linux paths).
UNIT_DIR="${WUI_UNIT_DIR:-/etc/systemd/system}"
SYSTEMD_RUN_DIR="${WUI_SYSTEMD_RUN_DIR:-/run/systemd/system}"
OPENRC_DIR="${WUI_OPENRC_DIR:-/etc/init.d}"
LOCALD_DIR="${WUI_LOCALD_DIR:-/etc/local.d}"
ETC_DIR="${WUI_ETC_DIR:-/etc/w-ui}"
BIN_DIR="${WUI_BIN_DIR:-/usr/local/bin}"
LOG_DIR="${WUI_LOG_DIR:-/var/log}"
SYSCTL_DIR="${WUI_SYSCTL_DIR:-/etc/sysctl.d}"
MODLOAD_DIR="${WUI_MODLOAD_DIR:-/etc/modules-load.d}"
ETC_MODULES_PATH="${WUI_ETC_MODULES_PATH:-/etc/modules}"
USR_SRC_DIR="${WUI_USR_SRC_DIR:-/usr/src}"
LIB_MODULES_DIR="${WUI_LIB_MODULES_DIR:-/lib/modules}"
DEFAULT_MASTER_DATA="${WUI_DEFAULT_MASTER_DATA:-/var/lib/w-ui}"
DEFAULT_AGENT_DATA="${WUI_DEFAULT_AGENT_DATA:-/var/lib/w-ui-agent}"
PROC_DIR="${WUI_PROC_DIR:-/proc}"
PROC_MODULES_PATH="${WUI_PROC_MODULES_PATH:-${PROC_DIR}/modules}"
PROC_SWAPS_PATH="${WUI_PROC_SWAPS_PATH:-${PROC_DIR}/swaps}"
SYS_NET_DIR="${WUI_SYS_NET_DIR:-/sys/class/net}"
FSTAB_PATH="${WUI_FSTAB_PATH:-/etc/fstab}"
SWAP_FILE_PATH="${WUI_SWAP_FILE_PATH:-/swapfile}"
FW_MANIFEST_PATH="${WUI_FW_MANIFEST_PATH:-${ETC_DIR}/firewall-manifest}"
NFT_CONF_PATHS="${WUI_NFT_CONF_PATHS:-/etc/nftables.conf /etc/nftables.nft /etc/sysconfig/nftables.conf}"
IPTABLES_V4_PATHS="${WUI_IPTABLES_V4_PATHS:-/etc/iptables/rules.v4 /etc/sysconfig/iptables /etc/iptables/iptables.rules}"
IPTABLES_V6_PATHS="${WUI_IPTABLES_V6_PATHS:-/etc/iptables/rules.v6 /etc/sysconfig/ip6tables /etc/iptables/ip6tables.rules}"
# Hermetic test recorder (A01): when set, ALL external host commands are recorded here instead of executed on the host!
EXEC_RECORDER="${WUI_EXEC_RECORDER:-}"
MOCK_RESPONSES="${WUI_MOCK_RESPONSES:-}"

usage() {
  cat <<'EOF'
W-UI 安全一键彻底卸载脚本

用法:
  sudo sh uninstall.sh [选项]

选项:
  --all                   卸载主控、节点 Agent 及已核实归属的加速组件（默认）
  --master                仅卸载 W-UI Master 主控及相关防火墙规则
  --agent                 仅卸载 W-UI Agent 节点端及已核实归属的加速组件
  --data-dir <目录>        显式指定自定义数据目录（会先校验 W-UI 归属与角色）
  --keep-data             保留数据库、证书、凭据、快照与全机加速模块，仅卸载程序与服务
  --keep-identity         保留节点长期凭据 (agent_auth.json) 与分身份目录，便于重装沿用旧身份
  --keep-pending-traffic  保留未确认上报的流量队列 (pending_traffic.json{,.retry})
  --dry-run               只读预览逐项待清理清单，不执行任何停止或删除操作
  -y, --yes               确认执行卸载（非交互管道未传 --yes 时默认进入 --dry-run 预览）
  -h, --help              显示帮助信息
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --all) MODE="all"; shift ;;
    --master) MODE="master"; shift ;;
    --agent) MODE="agent"; shift ;;
    --data-dir)
      [ $# -ge 2 ] || { echo "错误: --data-dir 缺少目录参数" >&2; exit 1; }
      CUSTOM_DATA_DIR="$2"; shift 2 ;;
    --keep-data) KEEP_DATA="true"; shift ;;
    --keep-identity) KEEP_IDENTITY="true"; shift ;;
    --keep-pending-traffic) KEEP_PENDING_TRAFFIC="true"; shift ;;
    --dry-run) DRY_RUN="true"; shift ;;
    -y|--yes) ASSUME_YES="true"; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "未知参数: $1" >&2; usage; exit 1 ;;
  esac
done

if [ "${WUI_ALLOW_NONROOT:-0}" != "1" ] && [ "$(id -u)" -ne 0 ]; then
  echo "请使用 root 权限运行卸载脚本，例如（先预览再确认）：" >&2
  echo "  curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/uninstall.sh | sudo sh -s -- --dry-run" >&2
  echo "  curl -fsSL https://raw.githubusercontent.com/hajimilvdou/w-ui/main/scripts/uninstall.sh | sudo sh -s -- --yes" >&2
  exit 1
fi

if [ -z "$EXEC_RECORDER" ]; then
  export HOME=/root
  export USER=root
  export LOGNAME=root
fi

UNINSTALL_MASTER="false"
UNINSTALL_AGENT="false"
case "$MODE" in
  all) UNINSTALL_MASTER="true"; UNINSTALL_AGENT="true" ;;
  master) UNINSTALL_MASTER="true" ;;
  agent) UNINSTALL_AGENT="true" ;;
esac

# --- Hermetic external command dispatcher (A01) ---
host_cmd_available() {
  bin="$1"
  if [ -n "$EXEC_RECORDER" ]; then
    if [ -n "$MOCK_RESPONSES" ] && [ -f "$MOCK_RESPONSES" ]; then
      grep -Fq "AVAIL|${bin}|1" "$MOCK_RESPONSES" 2>/dev/null && return 0
      grep -Fq "AVAIL|${bin}|0" "$MOCK_RESPONSES" 2>/dev/null && return 1
    fi
    return 0
  fi
  command -v "$bin" >/dev/null 2>&1
}

run_host_cmd() {
  if [ -n "$EXEC_RECORDER" ]; then
    printf 'CMD' >> "$EXEC_RECORDER"
    for arg in "$@"; do
      printf ' %s' "$arg" >> "$EXEC_RECORDER"
    done
    printf '\n' >> "$EXEC_RECORDER"
    cmdline="$*"
    if [ -n "$MOCK_RESPONSES" ] && [ -f "$MOCK_RESPONSES" ]; then
      while IFS='|' read -r m_pat m_rc m_out; do
        [ -n "$m_pat" ] || continue
        [ "$m_pat" = "AVAIL" ] && continue
        case "$cmdline" in
          *"$m_pat"*)
            [ -n "$m_out" ] && printf '%s\n' "$m_out"
            return "${m_rc:-0}"
            ;;
        esac
      done < "$MOCK_RESPONSES"
    fi
    return 0
  fi
  "$@"
}

# Safe fixed-string line removal that handles empty remaining output (grep exit code 1) cleanly (B10).
strip_lines_matching() {
  target_file="$1"
  needle="$2"
  [ -f "$target_file" ] && [ ! -L "$target_file" ] || return 0
  grep -Fq -- "$needle" "$target_file" 2>/dev/null || return 0
  tmp_file="${target_file}.wui.tmp"
  rc=0
  grep -Fv -- "$needle" "$target_file" > "$tmp_file" 2>/dev/null || rc=$?
  if [ "$rc" -le 1 ]; then
    mv -f "$tmp_file" "$target_file"
    return $?
  fi
  rm -f "$tmp_file"
  return 1
}

# --- Safe unit-file flag extraction (supports both systemd ExecStart= and OpenRC command_args="...") ---
extract_flag_from_unit() {
  unit_file="$1"
  flag="$2"
  [ -f "$unit_file" ] && [ ! -L "$unit_file" ] || return 0
  awk -v flg="$flag" '
    /^[[:space:]]*(ExecStart=|command_args=)/ {
      line = $0
      sub(/^[[:space:]]*(ExecStart=|command_args=)/, "", line)
      gsub(/^["\047]|["\047]$/, "", line)
      n = split(line, tok, /[[:space:]]+/)
      for (i = 1; i <= n; i++) {
        if (tok[i] == flg && i < n) {
          v = tok[i + 1]
          gsub(/^["\047]|["\047]$/, "", v)
          print v
          exit
        }
        if (index(tok[i], flg "=") == 1) {
          v = substr(tok[i], length(flg) + 2)
          gsub(/^["\047]|["\047]$/, "", v)
          print v
          exit
        }
      }
    }
  ' "$unit_file" 2>/dev/null || true
}

unit_has_bool_flag_true() {
  unit_file="$1"
  flag="$2"
  [ -f "$unit_file" ] && [ ! -L "$unit_file" ] || return 1
  awk -v flg="$flag" '
    /^[[:space:]]*(ExecStart=|command_args=)/ {
      line = $0
      sub(/^[[:space:]]*(ExecStart=|command_args=)/, "", line)
      gsub(/^["\047]|["\047]$/, "", line)
      n = split(line, tok, /[[:space:]]+/)
      for (i = 1; i <= n; i++) {
        if (tok[i] == flg || tok[i] == (flg "=true") || tok[i] == (flg "=1")) {
          found = 1
          exit
        }
        if (tok[i] == (flg "=false") || tok[i] == (flg "=0")) {
          found = 0
          exit
        }
      }
    }
    END { exit !found }
  ' "$unit_file" 2>/dev/null
}

extract_port_number() {
  addr="$1"
  port="$(printf '%s' "$addr" | awk -F: '{print $NF}')"
  case "$port" in
    ""|*[!0-9]*) return 0 ;;
  esac
  if [ "$port" -ge 1 ] && [ "$port" -le 65535 ]; then
    printf '%s\n' "$port"
  fi
}

canonicalize_dir() {
  raw="$1"
  [ -n "$raw" ] || return 1
  case "$raw" in
    *"*"*|*"?"*|*"["*|*"]"*) return 1 ;;
  esac
  case "/$raw/" in
    *"/../"*|*"/./"*) return 1 ;;
  esac
  [ -d "$raw" ] || return 1
  [ ! -L "$raw" ] || return 1
  (cd -- "$raw" 2>/dev/null && pwd -P) || return 1
}

is_forbidden_dir() {
  d="$1"
  case "$d" in
    ""|"/"|"/bin"|"/boot"|"/dev"|"/etc"|"/home"|"/lib"|"/lib64"|"/media"|"/mnt"|"/opt"|"/proc"|"/root"|"/run"|"/sbin"|"/srv"|"/sys"|"/tmp"|"/usr"|"/usr/local"|"/usr/local/bin"|"/var"|"/var/lib"|"/var/log"|"/var/tmp")
      return 0
      ;;
  esac
  return 1
}

# F01: Walk EVERY component under a verified base directory and reject any symlink at ANY level!
is_safe_rel_regular_file() {
  base="$1"
  rel="$2"
  [ -n "$base" ] && [ -d "$base" ] && [ ! -L "$base" ] || return 1
  [ -n "$rel" ] || return 1
  case "$rel" in
    /*|*"/../"*|*"/./"*|".."*|*"/..") return 1 ;;
  esac
  cur="$base"
  rem="$rel"
  while :; do
    case "$rem" in
      */*)
        seg="${rem%%/*}"
        rem="${rem#*/}"
        [ -n "$seg" ] || return 1
        cur="${cur}/${seg}"
        [ -d "$cur" ] && [ ! -L "$cur" ] || return 1
        ;;
      *)
        [ -n "$rem" ] || return 1
        cur="${cur}/${rem}"
        [ -f "$cur" ] && [ ! -L "$cur" ] || return 1
        return 0
        ;;
    esac
  done
}

is_safe_rel_dir() {
  base="$1"
  rel="$2"
  [ -n "$base" ] && [ -d "$base" ] && [ ! -L "$base" ] || return 1
  if [ -z "$rel" ]; then
    return 0
  fi
  case "$rel" in
    /*|*"/../"*|*"/./"*|".."*|*"/..") return 1 ;;
  esac
  cur="$base"
  rem="$rel"
  while :; do
    case "$rem" in
      */*)
        seg="${rem%%/*}"
        rem="${rem#*/}"
        [ -n "$seg" ] || return 1
        cur="${cur}/${seg}"
        [ -d "$cur" ] && [ ! -L "$cur" ] || return 1
        ;;
      *)
        [ -n "$rem" ] || return 1
        cur="${cur}/${rem}"
        [ -d "$cur" ] && [ ! -L "$cur" ] || return 1
        return 0
        ;;
    esac
  done
}

# --- Real W-UI Agent & Master ownership checks (F01 / F03) ---
# Real Agent long-term credential file: agent_auth.json (bootstrap.go:15, node_identity.go:20)
is_verified_wui_agent_auth() {
  base="$1"
  rel="$2"
  is_safe_rel_regular_file "$base" "$rel" || return 1
  f="${base}/${rel}"
  grep -Eq '"node_id"[[:space:]]*:[[:space:]]*[1-9][0-9]*' "$f" 2>/dev/null || return 1
  grep -Eq '"node_secret"[[:space:]]*:[[:space:]]*"[^"]+"' "$f" 2>/dev/null || return 1
  grep -Eq '"master_ws"[[:space:]]*:[[:space:]]*"wss?://' "$f" 2>/dev/null || return 1
  return 0
}

# Real Agent offline snapshot: snapshot.json (snapshot.go:22) 由 ConfigSyncPayload.WriteSnapshot 写入 node_id 和 version
is_verified_wui_snapshot() {
  base="$1"
  rel="$2"
  is_safe_rel_regular_file "$base" "$rel" || return 1
  f="${base}/${rel}"
  # --- WriteSnapshot 单行编码。只认根对象开头和必写字段，不能让内层对象认领整个目录 ---
  LC_ALL=C awk '
    NR == 1 && /^\{"version":[0-9]+,"node_id":[0-9]+,/ {
      ok = index($0, ",\"inbounds\":") && index($0, ",\"users\":") && index($0, ",\"blocked_users\":")
    }
    END { exit !(NR == 1 && ok) }
  ' "$f"
}

# Real Agent state owner marker: snapshot.json.owner (node_identity.go:78) is strictly 64 lowercase hex chars.
is_verified_wui_state_owner() {
  base="$1"
  rel="$2"
  is_safe_rel_regular_file "$base" "$rel" || return 1
  f="${base}/${rel}"
  grep -Eq '^[0-9a-f]{64}$' "$f" 2>/dev/null || return 1
  return 0
}

# Real TC eBPF owner file: firstpkt-owner.json (ebpf_firstpkt_mgr.go:15)
is_verified_wui_firstpkt_owner() {
  base="$1"
  rel="$2"
  is_safe_rel_regular_file "$base" "$rel" || return 1
  f="${base}/${rel}"
  grep -Eq '"prog_id"[[:space:]]*:[[:space:]]*[0-9]+' "$f" 2>/dev/null || return 1
  grep -Eq '"link_indices"[[:space:]]*:' "$f" 2>/dev/null || return 1
  return 0
}

is_hex64_name() {
  printf '%s' "$1" | grep -Eq '^[0-9a-f]{64}$'
}

has_verified_agent_markers() (
  dir="$1"
  [ -d "$dir" ] && [ ! -L "$dir" ] || return 1
  if is_verified_wui_agent_auth "$dir" "agent_auth.json" || \
     is_verified_wui_snapshot "$dir" "snapshot.json" || \
     is_verified_wui_state_owner "$dir" "snapshot.json.owner" || \
     is_verified_wui_firstpkt_owner "$dir" "firstpkt-owner.json" || \
     is_safe_rel_regular_file "$dir" ".wui-owner-agent" || \
     is_safe_rel_regular_file "$dir" "w-ui-install.token" || \
     is_safe_rel_regular_file "$dir" "w-ui-agent.pid" || \
     is_safe_rel_regular_file "$dir" "backups/tcpfit-swap-owned" || \
     is_safe_rel_regular_file "$dir" "backups/sysctl_prev.json" || \
     is_safe_rel_regular_file "$dir" "tcpfit-swap-owned"; then
    return 0
  fi
  if is_safe_rel_dir "$dir" "snapshot.json.nodes"; then
    for sub in "${dir}/snapshot.json.nodes"/*; do
      [ -d "$sub" ] && [ ! -L "$sub" ] || continue
      bn="$(basename -- "$sub")"
      is_hex64_name "$bn" || continue
      if is_verified_wui_snapshot "$dir" "snapshot.json.nodes/${bn}/snapshot.json"; then
        return 0
      fi
    done
  fi
  return 1
)

# Check W-UI directory ownership by role (prints "master", "agent", "both", or "none").
detect_dir_wui_roles() {
  dir="$1"
  has_master="no"
  has_agent="no"

  if is_safe_rel_regular_file "$dir" "w-ui.db" || \
     is_safe_rel_regular_file "$dir" ".wui-owner-master" || \
     is_safe_rel_regular_file "$dir" "w-ui-master.pid"; then
    has_master="yes"
  fi
  if is_safe_rel_dir "$dir" "local-agent" && has_verified_agent_markers "${dir}/local-agent"; then
    has_master="yes"
  fi

  if has_verified_agent_markers "$dir"; then
    has_agent="yes"
  fi

  if [ "$has_master" = "yes" ] && [ "$has_agent" = "yes" ]; then
    printf 'both\n'
  elif [ "$has_master" = "yes" ]; then
    printf 'master\n'
  elif [ "$has_agent" = "yes" ]; then
    printf 'agent\n'
  else
    printf 'none\n'
  fi
}

append_unique_line() {
  list="$1"
  item="$2"
  [ -n "$item" ] || { printf '%s' "$list"; return 0; }
  if printf '%s\n' "$list" | grep -Fqx -- "$item" 2>/dev/null; then
    printf '%s' "$list"
  elif [ -z "$list" ]; then
    printf '%s' "$item"
  else
    printf '%s\n%s' "$list" "$item"
  fi
}

# Build exact, role-scoped, symlink-verified per-file deletion plan (F01 / F03 / F09).
# Each entry is stored as "<base_dir>|<rel_path>" so deletion re-verifies every component!
FIRSTPKT_IDS=""
PLAN_DELETE_RELS=""
PLAN_RMDIR_RELS=""
PENDING_TRAFFIC_FOUND=""
SYMLINK_SKIPPED_NOTES=""

plan_rel_file() {
  base="$1"
  rel="$2"
  if is_safe_rel_regular_file "$base" "$rel"; then
    PLAN_DELETE_RELS="$(append_unique_line "$PLAN_DELETE_RELS" "${base}|${rel}")"
  fi
}

plan_rel_subdir_glob() {
  base="$1"
  subdir="$2"
  shift 2
  if [ -L "${base}/${subdir}" ]; then
    SYMLINK_SKIPPED_NOTES="$(append_unique_line "$SYMLINK_SKIPPED_NOTES" "检测到符号链接目录 ${base}/${subdir}，已跳过内部文件清理以防误删第三方文件")"
    return 0
  fi
  is_safe_rel_dir "$base" "$subdir" || return 0
  for pat in "$@"; do
    for abs in "${base}/${subdir}"/$pat; do
      [ -e "$abs" ] || [ -L "$abs" ] || continue
      bn="$(basename -- "$abs")"
      if [ -L "$abs" ]; then
        SYMLINK_SKIPPED_NOTES="$(append_unique_line "$SYMLINK_SKIPPED_NOTES" "检测到符号链接文件 ${base}/${subdir}/${bn}，已跳过")"
        continue
      fi
      plan_rel_file "$base" "${subdir}/${bn}"
    done
  done
}

plan_rel_rmdir() {
  base="$1"
  rel="$2"
  if is_safe_rel_dir "$base" "$rel"; then
    PLAN_RMDIR_RELS="$(append_unique_line "$PLAN_RMDIR_RELS" "${base}|${rel}")"
  fi
}

# F03: Plan ONLY real Agent persistence files! Recovery markers (tcpfit-swap-owned, backups/sysctl_prev.json)
# are NEVER added here — they are handled exclusively by Phase 4 after verified restoration (F09).
# --- 快照先删，仍在使用的 pending 不能单独删除 ---
plan_snapshot() {
  if [ -e "$1/$2" ] || [ -L "$1/$2" ]; then
    is_verified_wui_snapshot "$1" "$2" || return 0
    plan_rel_file "$1" "$2"
  fi
  plan_rel_file "$1" "$2.pending"
}

plan_agent_dir_items() {
  ad="$1"
  [ -d "$ad" ] && [ ! -L "$ad" ] || return 0
  has_verified_agent_markers "$ad" || return 0

  if [ "$KEEP_IDENTITY" != "true" ]; then
    if is_verified_wui_agent_auth "$ad" "agent_auth.json"; then
      plan_rel_file "$ad" "agent_auth.json"
    fi
    if is_verified_wui_state_owner "$ad" "snapshot.json.owner"; then
      plan_rel_file "$ad" "snapshot.json.owner"
    fi
  fi
  plan_rel_file "$ad" "w-ui-install.token"
  plan_rel_file "$ad" "w-ui-agent.pid"
  plan_rel_file "$ad" ".wui-owner-agent"
  if [ "$KEEP_IDENTITY" != "true" ]; then
    plan_snapshot "$ad" snapshot.json
  fi
  if is_verified_wui_firstpkt_owner "$ad" "firstpkt-owner.json"; then
    prog=$(sed -n 's/.*"prog_id" *: *\([1-9][0-9]*\).*/\1/p' "$ad/firstpkt-owner.json")
    [ -z "$prog" ] || FIRSTPKT_IDS="$(append_unique_line "$FIRSTPKT_IDS" "$prog")"
    plan_rel_file "$ad" "firstpkt-owner.json"
  fi

  for tf in pending_traffic.json pending_traffic.json.retry; do
    if is_safe_rel_regular_file "$ad" "$tf"; then
      PENDING_TRAFFIC_FOUND="$(append_unique_line "$PENDING_TRAFFIC_FOUND" "${ad}/${tf}")"
      if [ "$KEEP_PENDING_TRAFFIC" != "true" ]; then
        plan_rel_file "$ad" "$tf"
      fi
    fi
  done

  # Scoped per-identity subdirs: snapshot.json.nodes/<64-hex>/* (F03)
  if [ -L "${ad}/snapshot.json.nodes" ]; then
    SYMLINK_SKIPPED_NOTES="$(append_unique_line "$SYMLINK_SKIPPED_NOTES" "检测到符号链接目录 ${ad}/snapshot.json.nodes，已跳过")"
  elif is_safe_rel_dir "$ad" "snapshot.json.nodes"; then
    for sub in "${ad}/snapshot.json.nodes"/*; do
      [ -e "$sub" ] || [ -L "$sub" ] || continue
      if [ -L "$sub" ]; then
        SYMLINK_SKIPPED_NOTES="$(append_unique_line "$SYMLINK_SKIPPED_NOTES" "检测到符号链接 ${sub}，已跳过")"
        continue
      fi
      [ -d "$sub" ] || continue
      bn="$(basename -- "$sub")"
      is_hex64_name "$bn" || continue
      if [ "$KEEP_IDENTITY" != "true" ]; then
        plan_snapshot "$ad" "snapshot.json.nodes/$bn/snapshot.json"
      fi
      for tf in pending_traffic.json pending_traffic.json.retry; do
        if is_safe_rel_regular_file "$ad" "snapshot.json.nodes/${bn}/${tf}"; then
          PENDING_TRAFFIC_FOUND="$(append_unique_line "$PENDING_TRAFFIC_FOUND" "${ad}/snapshot.json.nodes/${bn}/${tf}")"
          if [ "$KEEP_PENDING_TRAFFIC" != "true" ] && [ "$KEEP_IDENTITY" != "true" ]; then
            plan_rel_file "$ad" "snapshot.json.nodes/${bn}/${tf}"
          fi
        fi
      done
      if [ "$KEEP_IDENTITY" != "true" ]; then
        plan_rel_rmdir "$ad" "snapshot.json.nodes/${bn}"
      fi
    done
    if [ "$KEEP_IDENTITY" != "true" ]; then
      plan_rel_rmdir "$ad" "snapshot.json.nodes"
    fi
  fi

  # Strictly W-UI-prefixed files inside real non-symlink backups/ and logs/ (F01).
  plan_rel_subdir_glob "$ad" "backups" "tcpfit-*.json" "w-ui-*.json"
  plan_rel_subdir_glob "$ad" "logs" "w-ui-agent*.log"
  plan_rel_rmdir "$ad" "backups"
  plan_rel_rmdir "$ad" "logs"
  plan_rel_rmdir "$ad" "cache"
  plan_rel_rmdir "$ad" "tmp"
  plan_rel_rmdir "$ad" ""
}

# F01: Plan ONLY verified Master files; NEVER follow symlink subdirs; NEVER match broad panel-*.key/pem!
plan_master_dir_items() {
  md="$1"
  [ -d "$md" ] && [ ! -L "$md" ] || return 0
  plan_rel_file "$md" "w-ui.db"
  plan_rel_file "$md" "w-ui.db-wal"
  plan_rel_file "$md" "w-ui.db-shm"
  plan_rel_file "$md" "w-ui.db-journal"
  plan_rel_file "$md" "w-ui-master.pid"
  plan_rel_file "$md" ".wui-owner-master"

  plan_rel_subdir_glob "$md" "backups" "w-ui-*.db" "w-ui-*.bak" "w-ui-*.tar.gz"
  plan_rel_subdir_glob "$md" "certs" "w-ui-*.pem" "w-ui-*.key" "sub-ip-*.pem" "sub-ip-*.key"
  plan_rel_subdir_glob "$md" "logs" "w-ui-master*.log"

  if [ -L "${md}/local-agent" ]; then
    SYMLINK_SKIPPED_NOTES="$(append_unique_line "$SYMLINK_SKIPPED_NOTES" "检测到符号链接目录 ${md}/local-agent，已跳过")"
  elif is_safe_rel_dir "$md" "local-agent" && has_verified_agent_markers "${md}/local-agent"; then
    plan_agent_dir_items "${md}/local-agent"
  fi
  plan_rel_rmdir "$md" "backups"
  plan_rel_rmdir "$md" "certs"
  plan_rel_rmdir "$md" "logs"
  plan_rel_rmdir "$md" "acme"
  plan_rel_rmdir "$md" "skins"
  plan_rel_rmdir "$md" "cache"
  plan_rel_rmdir "$md" "tmp"
  plan_rel_rmdir "$md" ""
}

META_PATH="$ETC_DIR/brutal_profile.json"
BRUTALCTL_PATH="$BIN_DIR/brutalctl"
MOD_LOAD_PATH="$MODLOAD_DIR/brutal.conf"

# BEGIN WUI_BRUTAL_CLEANUP
# --- 面板与独立卸载共用这段清单处理逻辑 ---
# 只读取安装器输出的固定字段，旧版无清单时保留模块。
read_brutal_manifest() {
  [ -f "$META_PATH" ] && [ ! -L "$META_PATH" ] || return 1
  manifest=$(tr -d '\n\r' < "$META_PATH")
  printf '%s\n' "$manifest" | grep -Eq '"managed_by"[[:space:]]*:[[:space:]]*"w-ui"' || return 1
  printf '%s\n' "$manifest" | grep -Eq '"pre_existing"[[:space:]]*:[[:space:]]*false[[:space:]]*[,}]' || return 1
  owned_ver=$(printf '%s\n' "$manifest" | sed -n 's/.*"installed_ver" *: *"\([0-9][0-9A-Za-z._-]*\)".*/\1/p')
  case "$owned_ver" in ""|*..*) return 1 ;; esac
  method=$(printf '%s\n' "$manifest" | sed -n 's/.*"install_method" *: *"\([a-z]*\)".*/\1/p')
  case "$method" in
    dkms)
      owned_src=$(printf '%s\n' "$manifest" | sed -n 's/.*"owned_source_dir" *: *"\([^"]*\)".*/\1/p')
      [ "$owned_src" = "$USR_SRC_DIR/tcp-brutal-$owned_ver" ] || return 1 ;;
    direct) ;;
    *) return 1 ;;
  esac
  # 每个内核的模块内容不同，逐文件核对安装时保存的摘要。
  modules=$(printf '%s\n' "$manifest" | sed -n 's/.*"owned_modules" *: *{\([^}]*\)}.*/\1/p' | tr ',' '\n' | sed -E 's/^ *"([^"]+)" *: *"([0-9a-f]{64})" *$/\1|\2/')
  [ -n "$modules" ] || return 1
  while IFS='|' read -r mp digest; do
    [ -n "$digest" ] || return 1
    rel=${mp#"$LIB_MODULES_DIR/"}
    [ "$mp" = "$LIB_MODULES_DIR/$rel" ] || return 1
    printf '%s\n' "$rel" | grep -Eq '^[0-9A-Za-z_+-][0-9A-Za-z._+-]*/(extra|updates/dkms)/brutal\.ko(\.(xz|zst|gz))?$' || return 1
  done <<EOF
$modules
EOF
}

# 兼容 DKMS 的 name/version 和 name, version 两种格式，按字段精确匹配。
brutal_kernels() {
  status=$(run_host_cmd dkms status) || return 1
  printf '%s\n' "$status" | awk -F'[,/ :]+' -v v="$owned_ver" '$1=="tcp-brutal" && ("v" $2)==("v" v) && $3 ~ /^[0-9]/ {print $3}'
}

remove_owned_brutal() (
  while IFS='|' read -r mp digest; do
    [ ! -L "$mp" ] || return 1
    if [ -f "$mp" ]; then
      current=$(sha256sum "$mp") || return 1
      if [ "${current%% *}" != "$digest" ]; then
        echo "模块内容已变更，保留 $mp" >&2
        return 1
      fi
    fi
  done <<EOF
$modules
EOF
  if [ "$method" = dkms ]; then
    host_cmd_available dkms || return 1
    kernels=$(brutal_kernels) || return 1
  fi
  # --- 卸载失败时，只有确认模块已不在内核中才继续清理磁盘 ---
  if ! host_cmd_available modprobe || ! run_host_cmd modprobe -r brutal >/dev/null 2>&1; then
    if [ ! -r "$PROC_MODULES_PATH" ] || ! awk '$1 == "brutal" { exit 1 }' "$PROC_MODULES_PATH"; then
      echo "内核模块仍被占用或无法确认卸载结果，保留文件和安装清单" >&2
      return 1
    fi
  fi
  while IFS='|' read -r mp digest; do
    rel=${mp#"$LIB_MODULES_DIR/"}
    kv=${rel%%/*}
    if [ "$method" = dkms ] && printf '%s\n' "$kernels" | grep -Fxq -- "$kv"; then
      # DKMS 可能在原路径恢复先前的模块，不能再次删除同一路径。
      run_host_cmd dkms remove -m tcp-brutal -v "$owned_ver" -k "$kv" || return 1
    else
      rm -f -- "$mp" || return 1
    fi
  done <<EOF
$modules
EOF
  if [ "$method" = dkms ]; then
    remaining=$(brutal_kernels) || return 1
    if [ -z "$remaining" ] && [ -d "$owned_src" ] && [ ! -L "$owned_src" ]; then
      rm -rf -- "$owned_src" || return 1
    fi
  fi
  if [ -f "$BRUTALCTL_PATH" ] && [ ! -L "$BRUTALCTL_PATH" ] && printf '%s\n' "$manifest" | grep -Eq '"owned_brutalctl" *: *true'; then
    tool_digest=$(printf '%s\n' "$manifest" | sed -nE 's/.*"brutalctl_sha256" *: *"([0-9a-f]{64})".*/\1/p')
    current=$(sha256sum "$BRUTALCTL_PATH") || return 1
    if [ "${current%% *}" = "$tool_digest" ]; then
      rm -f -- "$BRUTALCTL_PATH" || return 1
    else
      echo "工具已被替换或缺少原摘要，保留 $BRUTALCTL_PATH" >&2
    fi
  fi
  if [ -f "$MOD_LOAD_PATH" ] && [ ! -L "$MOD_LOAD_PATH" ] && printf '%s\n' "$manifest" | grep -Eq '"owned_modules_load" *: *true'; then
    if printf 'brutal\n' | cmp -s - "$MOD_LOAD_PATH"; then
      rm -f -- "$MOD_LOAD_PATH" || return 1
    else
      echo "开机配置已改动，保留 $MOD_LOAD_PATH，请核对其中的 brutal 加载项" >&2
    fi
  fi
  if printf '%s\n' "$manifest" | grep -Eq '"owned_modules_entry" *: *true' && [ -f "$ETC_MODULES_PATH" ] && [ ! -L "$ETC_MODULES_PATH" ]; then
    sed -i '/^brutal$/d' "$ETC_MODULES_PATH" || return 1
  fi
  if host_cmd_available depmod; then
    run_host_cmd depmod -a || return 1
  fi
  rm -f -- "$META_PATH"
)
# END WUI_BRUTAL_CLEANUP

# ==============================================================================
# PHASE 1: READ-ONLY PRE-FLIGHT INVENTORY, OWNERSHIP & PER-FILE PLAN
# (Zero stop/kill/delete side effects may occur before this phase succeeds!)
# ==============================================================================
RAW_CANDIDATE_DIRS=""
MASTER_DIRS=""
AGENT_DIRS=""
MASTER_PORTS=""
MASTER_STANDALONE_ACTIVE="false"
MASTER_PRESENT="false"
AGENT_PRESENT="false"

for uf in "${UNIT_DIR}/w-ui-master.service" "${OPENRC_DIR}/w-ui-master"; do
  if [ -f "$uf" ] && [ ! -L "$uf" ]; then
    MASTER_PRESENT="true"
    if unit_has_bool_flag_true "$uf" "--standalone"; then
      MASTER_STANDALONE_ACTIVE="true"
    fi
    d="$(extract_flag_from_unit "$uf" "--data-dir")"
    if [ -n "$d" ] && [ -d "${d}/local-agent" ] && [ ! -L "${d}/local-agent" ] && has_verified_agent_markers "${d}/local-agent"; then
      MASTER_STANDALONE_ACTIVE="true"
    fi
  fi
done
if [ "$MASTER_PRESENT" = "true" ] && [ -d "${DEFAULT_MASTER_DATA}/local-agent" ] && [ ! -L "${DEFAULT_MASTER_DATA}/local-agent" ] && has_verified_agent_markers "${DEFAULT_MASTER_DATA}/local-agent"; then
  MASTER_STANDALONE_ACTIVE="true"
fi
for uf in "${UNIT_DIR}/w-ui-agent.service" "${OPENRC_DIR}/w-ui-agent"; do
  if [ -f "$uf" ] && [ ! -L "$uf" ]; then
    AGENT_PRESENT="true"
  fi
done

if [ -n "$CUSTOM_DATA_DIR" ]; then
  if ! CANON_CUSTOM="$(canonicalize_dir "$CUSTOM_DATA_DIR")"; then
    echo "错误: --data-dir 路径不存在、为符号链接或包含非法通配/相对路径: ${CUSTOM_DATA_DIR}" >&2
    exit 1
  fi
  if is_forbidden_dir "$CANON_CUSTOM"; then
    echo "错误: 拒绝操作受保护的系统目录: ${CANON_CUSTOM}" >&2
    exit 1
  fi
  CUSTOM_ROLES="$(detect_dir_wui_roles "$CANON_CUSTOM")"
  if [ "$CUSTOM_ROLES" = "none" ]; then
    echo "错误: 目录 ${CANON_CUSTOM} 未发现已核实的 W-UI 归属标识（w-ui.db、agent_auth.json、snapshot.json 或 snapshot.json.owner），已中止卸载以防误删非项目数据。" >&2
    exit 1
  fi
  if [ "$MODE" = "agent" ] && [ "$CUSTOM_ROLES" = "master" ]; then
    echo "错误: 目录 ${CANON_CUSTOM} 仅包含 Master 主控数据，--agent 模式拒绝操作主控目录。" >&2
    exit 1
  fi
  if [ "$MODE" = "master" ] && [ "$CUSTOM_ROLES" = "agent" ]; then
    echo "错误: 目录 ${CANON_CUSTOM} 仅包含 Agent 节点数据，--master 模式拒绝操作节点目录。" >&2
    exit 1
  fi
  RAW_CANDIDATE_DIRS="$(append_unique_line "$RAW_CANDIDATE_DIRS" "$CANON_CUSTOM")"
fi

if [ "$UNINSTALL_MASTER" = "true" ]; then
  FOUND_UNIT_MASTER_DIR="false"
  for uf in "${UNIT_DIR}/w-ui-master.service" "${OPENRC_DIR}/w-ui-master"; do
    [ -f "$uf" ] && [ ! -L "$uf" ] || continue
    d="$(extract_flag_from_unit "$uf" "--data-dir")"
    if [ -n "$d" ]; then
      FOUND_UNIT_MASTER_DIR="true"
      RAW_CANDIDATE_DIRS="$(append_unique_line "$RAW_CANDIDATE_DIRS" "$d")"
    fi
    l="$(extract_flag_from_unit "$uf" "--listen")"
    p="$(extract_port_number "$l")"
    [ -n "$p" ] && MASTER_PORTS="$(append_unique_line "$MASTER_PORTS" "$p")"
    if unit_has_bool_flag_true "$uf" "--enable-tls"; then
      hp="$(extract_port_number "$(extract_flag_from_unit "$uf" "--https-addr")")"
      [ -n "$hp" ] && MASTER_PORTS="$(append_unique_line "$MASTER_PORTS" "$hp")"
      ht="$(extract_port_number "$(extract_flag_from_unit "$uf" "--http-addr")")"
      [ -n "$ht" ] && MASTER_PORTS="$(append_unique_line "$MASTER_PORTS" "$ht")"
    fi
  done
  if [ "$FOUND_UNIT_MASTER_DIR" = "false" ] && [ -z "$CUSTOM_DATA_DIR" ] && [ -d "$DEFAULT_MASTER_DATA" ]; then
    RAW_CANDIDATE_DIRS="$(append_unique_line "$RAW_CANDIDATE_DIRS" "$DEFAULT_MASTER_DATA")"
  fi
fi

if [ "$UNINSTALL_AGENT" = "true" ]; then
  FOUND_UNIT_AGENT_DIR="false"
  for uf in "${UNIT_DIR}/w-ui-agent.service" "${OPENRC_DIR}/w-ui-agent"; do
    [ -f "$uf" ] && [ ! -L "$uf" ] || continue
    d="$(extract_flag_from_unit "$uf" "--data-dir")"
    if [ -n "$d" ]; then
      FOUND_UNIT_AGENT_DIR="true"
      RAW_CANDIDATE_DIRS="$(append_unique_line "$RAW_CANDIDATE_DIRS" "$d")"
    fi
  done
  if [ "$FOUND_UNIT_AGENT_DIR" = "false" ] && [ -z "$CUSTOM_DATA_DIR" ] && [ -d "$DEFAULT_AGENT_DATA" ]; then
    RAW_CANDIDATE_DIRS="$(append_unique_line "$RAW_CANDIDATE_DIRS" "$DEFAULT_AGENT_DATA")"
  fi
fi

VERIFIED_DIRS=""
SKIPPED_DIRS=""

if [ -n "$RAW_CANDIDATE_DIRS" ]; then
  while IFS= read -r raw_d; do
    [ -n "$raw_d" ] || continue
    if ! canon="$(canonicalize_dir "$raw_d")"; then
      SKIPPED_DIRS="$(append_unique_line "$SKIPPED_DIRS" "${raw_d} (不存在或路径无效)")"
      continue
    fi
    if is_forbidden_dir "$canon"; then
      SKIPPED_DIRS="$(append_unique_line "$SKIPPED_DIRS" "${canon} (受保护系统目录)")"
      continue
    fi
    roles="$(detect_dir_wui_roles "$canon")"
    if [ "$roles" = "none" ]; then
      SKIPPED_DIRS="$(append_unique_line "$SKIPPED_DIRS" "${canon} (未发现已核实的 W-UI 归属标识)")"
      continue
    fi
    matched_role="no"
    if [ "$UNINSTALL_MASTER" = "true" ] && { [ "$roles" = "master" ] || [ "$roles" = "both" ]; }; then
      MASTER_DIRS="$(append_unique_line "$MASTER_DIRS" "$canon")"
      matched_role="yes"
    fi
    if [ "$UNINSTALL_AGENT" = "true" ] && { [ "$roles" = "agent" ] || [ "$roles" = "both" ]; }; then
      AGENT_DIRS="$(append_unique_line "$AGENT_DIRS" "$canon")"
      matched_role="yes"
    fi
    if [ "$matched_role" = "yes" ]; then
      VERIFIED_DIRS="$(append_unique_line "$VERIFIED_DIRS" "$canon")"
    else
      SKIPPED_DIRS="$(append_unique_line "$SKIPPED_DIRS" "${canon} (角色 ${roles} 不属于当前卸载模式 ${MODE})")"
    fi
  done <<EOF
$RAW_CANDIDATE_DIRS
EOF
fi

# Build exact per-file plan for data dirs (used by BOTH --dry-run preview AND real execution!).
if [ "$KEEP_DATA" != "true" ]; then
  if [ -n "$MASTER_DIRS" ]; then
    while IFS= read -r md; do
      [ -n "$md" ] && plan_master_dir_items "$md"
    done <<EOF
$MASTER_DIRS
EOF
  fi
  if [ -n "$AGENT_DIRS" ]; then
    while IFS= read -r ad; do
      [ -n "$ad" ] && plan_agent_dir_items "$ad"
    done <<EOF
$AGENT_DIRS
EOF
  fi
fi

# Check Docker containers via hermetic dispatcher BEFORE deciding host teardown (F02).
DOCKER_WUI_CONTAINERS=""
if host_cmd_available docker; then
  DOCKER_WUI_CONTAINERS="$(run_host_cmd docker ps --format '{{.Names}}' 2>/dev/null | grep -E '^(w-ui-master|w-ui-agent)$' || true)"
fi

# F02: Separate (1) verified W-UI presence, (2) role coexistence / --keep-data / running containers,
# and (3) explicit W-UI ownership of host-level TCP Brutal module!
HAS_VERIFIED_WUI_INSTALL="false"
if [ "$MASTER_PRESENT" = "true" ] || [ "$AGENT_PRESENT" = "true" ] || \
   [ -n "$VERIFIED_DIRS" ] || \
   [ -f "${BIN_DIR}/w-ui-master" ] || [ -f "${BIN_DIR}/w-ui-agent" ] || \
   [ -f "${SYSCTL_DIR}/99-w-ui-tuning.conf" ] || \
   [ -f "${UNIT_DIR}/w-ui-tcpfit-qdisc.service" ] || [ -f "${LOCALD_DIR}/w-ui-tcpfit-qdisc.start" ] || \
   [ -f "${UNIT_DIR}/w-ui-tcpfit-route.service" ] || [ -f "${LOCALD_DIR}/w-ui-tcpfit-route.start" ] || \
   [ -f "$FW_MANIFEST_PATH" ] || \
   read_brutal_manifest; then
  HAS_VERIFIED_WUI_INSTALL="true"
fi

TEARDOWN_HOST_NET="false"
HOST_NET_SKIP_REASON=""
if [ "$KEEP_DATA" = "true" ]; then
  HOST_NET_SKIP_REASON="已启用 --keep-data，跳过全机加速模块与系统调优清理"
elif [ -n "$DOCKER_WUI_CONTAINERS" ]; then
  HOST_NET_SKIP_REASON="检测到运行中的 W-UI 容器，跳过全机加速模块清理"
elif [ "$HAS_VERIFIED_WUI_INSTALL" != "true" ]; then
  HOST_NET_SKIP_REASON="本机未发现已核实的 W-UI 安装，拒绝触碰主机级模块或网络配置"
elif [ "$MODE" = "all" ]; then
  TEARDOWN_HOST_NET="true"
elif [ "$MODE" = "agent" ]; then
  if [ "$MASTER_PRESENT" = "true" ]; then
    HOST_NET_SKIP_REASON="本机仍存在 W-UI Master（可能包含内置节点），保留共用加速模块"
  else
    TEARDOWN_HOST_NET="true"
  fi
elif [ "$MODE" = "master" ]; then
  if [ "$AGENT_PRESENT" = "true" ]; then
    HOST_NET_SKIP_REASON="本机仍存在独立 W-UI Agent，保留共用加速模块"
  elif [ "$MASTER_STANDALONE_ACTIVE" = "true" ]; then
    TEARDOWN_HOST_NET="true"
  else
    HOST_NET_SKIP_REASON="仅卸载纯主控角色，不触碰节点加速模块"
  fi
fi

# F02: Host-level TCP Brutal removal requires BOTH TEARDOWN_HOST_NET=true AND explicit W-UI ownership!
TEARDOWN_BRUTAL_MODULE="false"
BRUTAL_SKIP_REASON=""
if [ "$TEARDOWN_HOST_NET" != "true" ]; then
  BRUTAL_SKIP_REASON="$HOST_NET_SKIP_REASON"
elif read_brutal_manifest; then
  TEARDOWN_BRUTAL_MODULE="true"
else
  BRUTAL_SKIP_REASON="缺少完整的 W-UI 自管模块清单 (${ETC_DIR}/brutal_profile.json managed_by=w-ui 且 pre_existing=false)，默认保留主机已有 TCP Brutal 模块"
fi

HAD_TCPFIT_QDISC="false"
HAD_TCPFIT_ROUTE="false"
HAD_TCPFIT_SYSCTL="false"
[ -f "${UNIT_DIR}/w-ui-tcpfit-qdisc.service" ] || [ -f "${LOCALD_DIR}/w-ui-tcpfit-qdisc.start" ] && HAD_TCPFIT_QDISC="true"
[ -f "${UNIT_DIR}/w-ui-tcpfit-route.service" ] || [ -f "${LOCALD_DIR}/w-ui-tcpfit-route.start" ] && HAD_TCPFIT_ROUTE="true"
[ -f "${SYSCTL_DIR}/99-w-ui-tuning.conf" ] && HAD_TCPFIT_SYSCTL="true"

# Non-interactive pipe without explicit --yes defaults to read-only --dry-run preview!
if [ "$DRY_RUN" != "true" ] && [ "$ASSUME_YES" != "true" ] && [ ! -t 0 ]; then
  echo "提示: 非交互模式未传入 --yes，已自动切换为只读预览模式 (--dry-run)。"
  echo "确认无误后请在命令末尾加上 --yes 正式执行。"
  echo ""
  DRY_RUN="true"
fi

echo "================================================================"
echo "  W-UI 卸载清单预检 (模式: ${MODE} | 保留数据: ${KEEP_DATA} | 保留身份: ${KEEP_IDENTITY} | 仅预览: ${DRY_RUN})"
echo "================================================================"
echo "  主控服务       : $([ "$UNINSTALL_MASTER" = "true" ] && echo "待停止并移除" || echo "保持不变")"
echo "  节点 Agent     : $([ "$UNINSTALL_AGENT" = "true" ] && echo "待停止并移除" || echo "保持不变")"
echo "  TC eBPF/TCPFit : $([ "$TEARDOWN_HOST_NET" = "true" ] && echo "待清理 W-UI 专属项 (TC pref 4219 handle 0x1 wui_firstpkt / 99-w-ui-tuning.conf / TCPFit 服务)" || echo "跳过（${HOST_NET_SKIP_REASON}）")"
echo "  TCP Brutal 模块: $([ "$TEARDOWN_BRUTAL_MODULE" = "true" ] && echo "已核实 W-UI 独占归属，待卸载" || echo "保留（${BRUTAL_SKIP_REASON}）")"
if [ -n "$VERIFIED_DIRS" ]; then
  echo "  已核实目录     : $(printf '%s' "$VERIFIED_DIRS" | tr '\n' ' ')（仅删除清单内逐级非链接 W-UI 文件，空目录非递归 rmdir）"
fi
if [ -n "$PLAN_DELETE_RELS" ]; then
  echo "  计划删除文件   :"
  while IFS='|' read -r pb pr; do
    [ -n "$pb" ] && [ -n "$pr" ] && echo "    - ${pb}/${pr}"
  done <<EOF
$PLAN_DELETE_RELS
EOF
fi
if [ -n "$PENDING_TRAFFIC_FOUND" ]; then
  if [ "$KEEP_PENDING_TRAFFIC" = "true" ] || [ "$KEEP_DATA" = "true" ]; then
    echo "  未确认流量记录 : 已保留 ($(printf '%s' "$PENDING_TRAFFIC_FOUND" | tr '\n' ' '))"
  else
    echo "  未确认流量记录 : 将随卸载清理 ($(printf '%s' "$PENDING_TRAFFIC_FOUND" | tr '\n' ' ')；如需保留请加 --keep-pending-traffic)"
  fi
fi
if [ -n "$SYMLINK_SKIPPED_NOTES" ]; then
  echo "  符号链接保护   : $(printf '%s' "$SYMLINK_SKIPPED_NOTES" | tr '\n' '; ')"
fi
if [ -n "$SKIPPED_DIRS" ]; then
  echo "  已跳过目录     : $(printf '%s' "$SKIPPED_DIRS" | tr '\n' '; ')"
fi
if [ -n "$DOCKER_WUI_CONTAINERS" ]; then
  echo "  运行中容器     : $(printf '%s' "$DOCKER_WUI_CONTAINERS" | tr '\n' ' ')（请先执行 docker rm -f 后再清理数据）"
fi
echo "================================================================"

if [ "$DRY_RUN" = "true" ]; then
  echo "[DRY-RUN] 未执行任何停止、清理或删除操作。"
  exit 0
fi

if [ "$ASSUME_YES" != "true" ] && [ -t 0 ]; then
  printf "确认按以上清单执行卸载？[y/N]: "
  read -r ans || true
  case "$ans" in
    y|Y|yes|YES) ;;
    *) echo "已取消卸载。"; exit 0 ;;
  esac
fi

PARTIAL_FAIL="0"
MANUAL_NOTES=""

if [ -n "$SYMLINK_SKIPPED_NOTES" ]; then
  while IFS= read -r sn; do
    [ -n "$sn" ] && MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "$sn")"
  done <<EOF
$SYMLINK_SKIPPED_NOTES
EOF
fi

if [ -n "$DOCKER_WUI_CONTAINERS" ]; then
  PARTIAL_FAIL="1"
  MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "检测到运行中的 W-UI Docker 容器 ($(printf '%s' "$DOCKER_WUI_CONTAINERS" | tr '\n' ' '))，已跳过删除数据文件与全机加速模块，请先 docker rm -f 后重试")"
fi

# ==============================================================================
# PHASE 2: STOP SERVICES & VERIFIED W-UI PROCESSES (STRICT ROLE SCOPING, F01)
# ==============================================================================
echo "[1/6] 停止服务并释放监听端口..."
stop_service() {
  svc="$1"
  if host_cmd_available systemctl && [ -d "$SYSTEMD_RUN_DIR" ]; then
    run_host_cmd systemctl stop "$svc" >/dev/null 2>&1 || true
    run_host_cmd systemctl disable "$svc" >/dev/null 2>&1 || true
  fi
  if host_cmd_available rc-service && [ -f "${OPENRC_DIR}/${svc}" ]; then
    run_host_cmd rc-service "$svc" stop >/dev/null 2>&1 || true
    run_host_cmd rc-update del "$svc" default >/dev/null 2>&1 || true
  fi
  rm -f "${UNIT_DIR}/${svc}.service" "${OPENRC_DIR}/${svc}"
}

if [ "$UNINSTALL_MASTER" = "true" ]; then
  stop_service w-ui-master
fi
if [ "$UNINSTALL_AGENT" = "true" ]; then
  stop_service w-ui-agent
fi
if [ "$TEARDOWN_HOST_NET" = "true" ]; then
  stop_service w-ui-tcpfit-qdisc
  stop_service w-ui-tcpfit-route
  rm -f "${LOCALD_DIR}/w-ui-tcpfit-qdisc.start" "${LOCALD_DIR}/w-ui-tcpfit-route.start"
fi

if host_cmd_available systemctl && [ -d "$SYSTEMD_RUN_DIR" ]; then
  run_host_cmd systemctl daemon-reload >/dev/null 2>&1 || true
  run_host_cmd systemctl reset-failed >/dev/null 2>&1 || true
fi

# F01: Only signal PIDs whose /proc/<pid>/exe resolves to the exact role binary being uninstalled!
kill_verified_procs() {
  sig="$1"
  for pid_path in "${PROC_DIR}"/[0-9]*; do
    [ -d "$pid_path" ] || continue
    pid="$(basename -- "$pid_path")"
    exe="$(readlink -f "${pid_path}/exe" 2>/dev/null || true)"
    [ -n "$exe" ] || continue
    matched="no"
    if [ "$UNINSTALL_MASTER" = "true" ] && [ "$exe" = "${BIN_DIR}/w-ui-master" ]; then
      matched="yes"
    fi
    if [ "$UNINSTALL_AGENT" = "true" ] && [ "$exe" = "${BIN_DIR}/w-ui-agent" ]; then
      matched="yes"
    fi
    if [ "$matched" = "yes" ]; then
      run_host_cmd kill "-${sig}" "$pid" >/dev/null 2>&1 || true
    fi
  done
}

kill_verified_procs TERM
if [ -z "$EXEC_RECORDER" ]; then
  sleep 1
fi
kill_verified_procs KILL

# ==============================================================================
# PHASE 3: CLEAN TC eBPF & W-UI-OWNED TCP BRUTAL MODULE (F02 / B06)
# ==============================================================================
TC_CLEAN=false
echo "[2/6] 清理已核实归属的 TC eBPF 挂件与加速内核模块..."
if [ "$TEARDOWN_HOST_NET" = "true" ]; then
  TC_CLEAN=true
  if [ -n "$FIRSTPKT_IDS" ]; then
    if ! host_cmd_available tc || [ ! -d "$SYS_NET_DIR" ]; then
      TC_CLEAN=false
    else
      for dev_path in "$SYS_NET_DIR"/*; do
        [ -e "$dev_path" ] || continue
        dev=$(basename -- "$dev_path")
        [ "$dev" != lo ] || continue
        if ! rules=$(run_host_cmd tc filter show dev "$dev" egress 2>/dev/null); then
          TC_CLEAN=false
          continue
        fi
        id=$(printf '%s\n' "$rules" | awk '/wui_firstpkt/ && /pref 4219 / && /handle 0x1 / {for(i=1;i<NF;i++) if($i=="id") print $(i+1)}')
        if [ -n "$id" ] && printf '%s\n' "$FIRSTPKT_IDS" | grep -Fxq -- "$id"; then
          run_host_cmd tc filter del dev "$dev" egress pref 4219 handle 0x1 bpf || TC_CLEAN=false
        fi
      done
    fi
    if [ "$TC_CLEAN" = false ]; then
      PARTIAL_FAIL=1
      MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "TC 规则未能核实或移除，保留 firstpkt-owner.json 供重试")"
    fi
  fi
fi

if [ "$TEARDOWN_BRUTAL_MODULE" = "true" ]; then
  if ! remove_owned_brutal; then
    PARTIAL_FAIL="1"
    MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "Brutal 清理未完成，归属清单已保留，请核对 $META_PATH")"
  fi
else
  if [ -n "$BRUTAL_SKIP_REASON" ]; then
    MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "已保留主机 TCP Brutal 内核模块：${BRUTAL_SKIP_REASON}")"
  fi
fi

# ==============================================================================
# PHASE 4: RESTORE TCPFIT PERSISTENCE & VERIFIED W-UI SWAPFILE (F09)
# ==============================================================================
echo "[3/6] 清理 W-UI 系统调优配置与已核实归属的 Swap..."
if [ "$TEARDOWN_HOST_NET" = "true" ]; then
  rm -f "${SYSCTL_DIR}/99-w-ui-tuning.conf" "${MODLOAD_DIR}/w-ui-bbr.conf" || PARTIAL_FAIL="1"
  if [ "$HAD_TCPFIT_QDISC" = "true" ] || [ "$HAD_TCPFIT_ROUTE" = "true" ]; then
    # F09: Never blindly run `tc qdisc del` or `ip route replace` on the current default NIC
    # because the active egress interface or admin rules may have changed since install!
    MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "已移除 W-UI TCPFit 开机队列/路由持久化服务；未改动当前网卡实时队列与默认路由，如需立即调整请手动检查 tc qdisc show / ip route show")"
  fi
  # --- 上次重载失败时调优文件可能已删除，按仍在的备份继续清理 ---
  if [ "$HAD_TCPFIT_SYSCTL" != true ]; then
    while IFS= read -r vd; do
      [ -n "$vd" ] || continue
      if is_safe_rel_regular_file "$vd" backups/sysctl_prev.json || is_safe_rel_regular_file "$vd" local-agent/backups/sysctl_prev.json; then
        HAD_TCPFIT_SYSCTL=true
        break
      fi
    done <<EOF
$VERIFIED_DIRS
EOF
  fi
  SYSCTL_OK=false
  if [ "$HAD_TCPFIT_SYSCTL" = true ]; then
    if host_cmd_available sysctl && run_host_cmd sysctl --system >/dev/null 2>&1; then
      SYSCTL_OK=true
    else
      PARTIAL_FAIL=1
      MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "系统参数重载失败，保留 sysctl_prev.json")"
    fi
  fi

  # F09: Recovery markers (tcpfit-swap-owned) are handled EXCLUSIVELY here and NEVER in PLAN_DELETE_RELS!
  # Delete marker ONLY after verified swapoff + swapfile deletion; preserve on failure or skipped teardown!
  if [ -n "$VERIFIED_DIRS" ]; then
    while IFS= read -r vd; do
      [ -n "$vd" ] || continue
      for rel_marker in "backups/tcpfit-swap-owned" "local-agent/backups/tcpfit-swap-owned" "tcpfit-swap-owned"; do
        is_safe_rel_regular_file "$vd" "$rel_marker" || continue
        marker="${vd}/${rel_marker}"
        swap_off_ok="true"
        if [ -f "$SWAP_FILE_PATH" ] && [ ! -L "$SWAP_FILE_PATH" ]; then
          if ! run_host_cmd swapoff "$SWAP_FILE_PATH" >/dev/null 2>&1; then
            if [ ! -r "$PROC_SWAPS_PATH" ] || grep -Fq -- "$SWAP_FILE_PATH" "$PROC_SWAPS_PATH" 2>/dev/null; then
              swap_off_ok="false"
            fi
          fi
        fi
        if [ "$swap_off_ok" = "true" ]; then
          if ! rm -f -- "$SWAP_FILE_PATH" || ! strip_lines_matching "$FSTAB_PATH" '# w-ui-tcpfit-swap' || ! rm -f -- "$marker"; then
            PARTIAL_FAIL="1"
            MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "Swap 或 fstab 清理未完成，请核对 $marker")"
          fi
        else
          PARTIAL_FAIL="1"
          MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "swapoff ${SWAP_FILE_PATH} 失败，已保留归属标记 ${marker} 以便重试")"
        fi
      done
      # Only remove sysctl_prev.json after sysctl reload path ran cleanly!
      if [ "$SYSCTL_OK" = true ]; then
        for rel_sp in "backups/sysctl_prev.json" "local-agent/backups/sysctl_prev.json"; do
          if is_safe_rel_regular_file "$vd" "$rel_sp"; then
            rm -f -- "${vd}/${rel_sp}" || PARTIAL_FAIL="1"
          fi
        done
      fi
    done <<EOF
$VERIFIED_DIRS
EOF
  fi
fi

# ==============================================================================
# PHASE 5: RESTORE ONLY W-UI-OWNED FIREWALL RULES (F09: NEVER DROP UN-REVOKED ROWS)
# --- 正常停机已经回收。异常退出时用同一执行器核对标记，失败保留清单和重试工具 ---
cleanup_node_ports() {
  role_bin="${BIN_DIR}/w-ui-$1"
  while IFS= read -r role_dir; do
    [ -n "$role_dir" ] || continue
    marker_dir="$role_dir"
    if [ "$1" = master ]; then
      is_safe_rel_dir "$role_dir" local-agent || continue
      marker_dir="$role_dir/local-agent"
    fi
    for marker in firewall-ports.json snapshot.json.porthop.nft snapshot.json.porthop.iptables snapshot.json.porthop.ip6tables; do
      is_safe_rel_regular_file "$marker_dir" "$marker" || continue
      if [ -L "$role_bin" ] || [ ! -x "$role_bin" ] || ! run_host_cmd "$role_bin" --cleanup-firewall --data-dir "$role_dir" </dev/null; then
        echo "节点规则未完全清理，已保留记录和程序。请核对 $marker_dir 后重新卸载。" >&2
        exit 1
      fi
      break
    done
  done <<EOF
$2
EOF
}
cleanup_node_ports master "$MASTER_DIRS"
cleanup_node_ports agent "$AGENT_DIRS"
# ==============================================================================
echo "[4/6] 复原防火墙端口规则..."
cleanup_nft_wui_rules() {
  if host_cmd_available nft; then
    nft_del_err_file="$(mktemp 2>/dev/null || echo "")"
    run_host_cmd nft -a list ruleset 2>/dev/null | awk '
      /^table / { fam=$2; tbl=$3 }
      /^[[:space:]]+chain / { chn=$2 }
      /comment "w-ui-master"/ {
        for (i=1; i<=NF; i++) {
          if ($i == "handle" && (i+1) <= NF) {
            print fam, tbl, chn, $(i+1)
          }
        }
      }
    ' | while read -r fam tbl chn hdl; do
      [ -n "$hdl" ] || continue
      if ! run_host_cmd nft delete rule "$fam" "$tbl" "$chn" handle "$hdl" >/dev/null 2>&1; then
        [ -n "$nft_del_err_file" ] && printf '1\n' >> "$nft_del_err_file"
      fi
    done
    if [ -n "$nft_del_err_file" ]; then
      if [ -s "$nft_del_err_file" ]; then
        PARTIAL_FAIL="1"
        MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "部分 nftables 规则撤回失败，请手动核对 nft list ruleset")"
      fi
      rm -f "$nft_del_err_file"
    fi
  fi
  for nf in $NFT_CONF_PATHS; do
    if [ -f "$nf" ] && [ ! -L "$nf" ]; then
      strip_lines_matching "$nf" 'comment "w-ui-master"' || PARTIAL_FAIL="1"
    fi
  done
}

cleanup_iptables_wui_rules() {
  for bin in iptables ip6tables; do
    if host_cmd_available "$bin"; then
      ipt_del_err_file="$(mktemp 2>/dev/null || echo "")"
      run_host_cmd "$bin" -S INPUT 2>/dev/null | grep -E -- '--comment "?w-ui-master"?' | sed 's/^-A /-D /; s/--comment "w-ui-master"/--comment w-ui-master/g' | while IFS= read -r rule; do
        [ -n "$rule" ] || continue
        # shellcheck disable=SC2086
        if ! run_host_cmd "$bin" $rule >/dev/null 2>&1; then
          [ -n "$ipt_del_err_file" ] && printf '1\n' >> "$ipt_del_err_file"
        fi
      done
      if [ -n "$ipt_del_err_file" ]; then
        if [ -s "$ipt_del_err_file" ]; then
          PARTIAL_FAIL="1"
          MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "部分 ${bin} 规则撤回失败，请手动核对 ${bin} -S INPUT")"
        fi
        rm -f "$ipt_del_err_file"
      fi
    fi
    if [ "$bin" = "iptables" ]; then
      paths="$IPTABLES_V4_PATHS"
    else
      paths="$IPTABLES_V6_PATHS"
    fi
    for pf in $paths; do
      if [ -f "$pf" ] && [ ! -L "$pf" ]; then
        strip_lines_matching "$pf" 'w-ui-master' || PARTIAL_FAIL="1"
      fi
    done
  done
}

if [ "$UNINSTALL_MASTER" = "true" ]; then
  cleanup_nft_wui_rules
  cleanup_iptables_wui_rules
  if [ -f "$FW_MANIFEST_PATH" ] && [ ! -L "$FW_MANIFEST_PATH" ]; then
    FAILED_MANIFEST_LINES=""
    while IFS='|' read -r fw_backend fw_proto fw_port fw_action _extra; do
      [ -n "$fw_backend" ] && [ -n "$fw_port" ] && [ "$fw_port" != "22" ] || continue
      raw_line="${fw_backend}|${fw_proto}|${fw_port}|${fw_action}${_extra:+|${_extra}}"
      case "$fw_backend" in
        firewalld)
          if ! host_cmd_available firewall-cmd || ! run_host_cmd firewall-cmd --state >/dev/null 2>&1; then
            # F09: Tool missing or service inactive -> KEEP manifest line for retry!
            PARTIAL_FAIL="1"
            FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "$raw_line")"
            continue
          fi
          case "$fw_action" in
            runtime_added)
              if ! run_host_cmd firewall-cmd --remove-port="${fw_port}/${fw_proto}" >/dev/null 2>&1; then
                PARTIAL_FAIL="1"
                FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "$raw_line")"
              fi
              ;;
            permanent_added)
              if ! run_host_cmd firewall-cmd --permanent --remove-port="${fw_port}/${fw_proto}" >/dev/null 2>&1; then
                PARTIAL_FAIL="1"
                FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "$raw_line")"
              fi
              ;;
            added)
              ok_rt="true"; ok_pm="true"
              run_host_cmd firewall-cmd --remove-port="${fw_port}/${fw_proto}" >/dev/null 2>&1 || ok_rt="false"
              run_host_cmd firewall-cmd --permanent --remove-port="${fw_port}/${fw_proto}" >/dev/null 2>&1 || ok_pm="false"
              if [ "$ok_rt" != "true" ] && [ "$ok_pm" != "true" ]; then
                PARTIAL_FAIL="1"
                FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "$raw_line")"
              elif [ "$ok_rt" != "true" ]; then
                PARTIAL_FAIL="1"
                FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "firewalld|${fw_proto}|${fw_port}|runtime_added")"
              elif [ "$ok_pm" != "true" ]; then
                PARTIAL_FAIL="1"
                FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "firewalld|${fw_proto}|${fw_port}|permanent_added")"
              fi
              ;;
            *)
              # Preserve unrecognized action rows rather than silently dropping them.
              PARTIAL_FAIL="1"
              FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "$raw_line")"
              ;;
          esac
          ;;
        ufw)
          if [ "$fw_action" = "added" ]; then
            if ! host_cmd_available ufw || ! run_host_cmd ufw status 2>/dev/null | grep -qi 'Status: active'; then
              # F09: UFW missing or inactive -> KEEP manifest line for retry!
              PARTIAL_FAIL="1"
              FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "$raw_line")"
              continue
            fi
            if ! run_host_cmd ufw delete allow "${fw_port}/${fw_proto}" >/dev/null 2>&1; then
              PARTIAL_FAIL="1"
              FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "$raw_line")"
            fi
          fi
          ;;
        *)
          # F09: Preserve any other manifest backend rows (e.g. comment-less nft) rather than losing record!
          PARTIAL_FAIL="1"
          FAILED_MANIFEST_LINES="$(append_unique_line "$FAILED_MANIFEST_LINES" "$raw_line")"
          ;;
      esac
    done < "$FW_MANIFEST_PATH"
    if [ -n "$FAILED_MANIFEST_LINES" ]; then
      printf '%s\n' "$FAILED_MANIFEST_LINES" > "$FW_MANIFEST_PATH"
      MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "部分防火墙规则未能撤回（工具不可用、服务未运行或删除失败），已保留剩余条目在 ${FW_MANIFEST_PATH} 供重试")"
    else
      rm -f "$FW_MANIFEST_PATH"
    fi
  elif [ -n "$MASTER_PORTS" ]; then
    MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "未找到防火墙记录清单；如使用 firewalld/UFW 请按需核对并手动关闭面板端口: $(printf '%s' "$MASTER_PORTS" | tr '\n' ' ')")"
  fi
fi

# ==============================================================================
# PHASE 6: DELETE BINARIES, LOGS & EXACT PLANNED W-UI FILES ONLY (F01 RE-CHECK!)
# ==============================================================================
echo "[5/6] 删除二进制文件与清单内已核实的 W-UI 文件..."
if [ "$UNINSTALL_MASTER" = "true" ]; then
  rm -f "${BIN_DIR}/w-ui-master" "${BIN_DIR}/w-ui-master.bak" "${BIN_DIR}/w-ui-master.new"
  rm -f "${LOG_DIR}/w-ui-master.log"
fi
if [ "$UNINSTALL_AGENT" = "true" ]; then
  rm -f "${BIN_DIR}/w-ui-agent" "${BIN_DIR}/w-ui-agent.bak" "${BIN_DIR}/w-ui-agent.new"
  rm -f "${LOG_DIR}/w-ui-agent.log"
fi

if [ "$KEEP_DATA" != "true" ]; then
  if [ "$UNINSTALL_MASTER" = "true" ]; then
    rm -f "${ETC_DIR}/master.env"
  fi
  rmdir "$ETC_DIR" 2>/dev/null || true
fi

if [ "$KEEP_DATA" != "true" ] && [ -z "$DOCKER_WUI_CONTAINERS" ]; then
  if [ -n "$PLAN_DELETE_RELS" ]; then
    while IFS='|' read -r pb pr; do
      [ -n "$pb" ] && [ -n "$pr" ] || continue
      # F01: Re-verify EVERY intermediate directory component and target file is NOT a symlink right before unlink!
      if is_safe_rel_regular_file "$pb" "$pr"; then
        case "$pr" in
          *snapshot.json)
            is_verified_wui_snapshot "$pb" "$pr" || continue ;;
          *snapshot.json.pending)
            if [ -e "$pb/${pr%.pending}" ]; then continue; fi ;;
          *firstpkt-owner.json)
            if [ "$TC_CLEAN" != true ]; then continue; fi ;;
        esac
        rm -f -- "${pb}/${pr}" || PARTIAL_FAIL="1"
      fi
    done <<EOF
$PLAN_DELETE_RELS
EOF
  fi
  # Non-recursive rmdir: ONLY deletes real non-symlink subdirs/data-dirs that became completely empty!
  if [ -n "$PLAN_RMDIR_RELS" ]; then
    while IFS='|' read -r rb rr; do
      [ -n "$rb" ] || continue
      if is_safe_rel_dir "$rb" "$rr"; then
        target_d="$rb"
        [ -n "$rr" ] && target_d="${rb}/${rr}"
        rmdir -- "$target_d" 2>/dev/null || true
      fi
    done <<EOF
$PLAN_RMDIR_RELS
EOF
  fi
  if [ -n "$VERIFIED_DIRS" ]; then
    while IFS= read -r vd; do
      [ -n "$vd" ] || continue
      if [ -d "$vd" ]; then
        MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "目录 ${vd} 仍保留（包含非目标角色、保留身份/流量、待恢复标记或第三方文件；仅清理了清单内的 W-UI 文件）")"
      fi
    done <<EOF
$VERIFIED_DIRS
EOF
  fi
fi

# ==============================================================================
# PHASE 7: REAL POST-UNINSTALL VERIFICATION
# ==============================================================================
echo "[6/6] 核实卸载结果..."
if [ "$UNINSTALL_MASTER" = "true" ] && [ -e "${BIN_DIR}/w-ui-master" ]; then
  PARTIAL_FAIL="1"
  MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "残留二进制: ${BIN_DIR}/w-ui-master")"
fi
if [ "$UNINSTALL_AGENT" = "true" ] && [ -e "${BIN_DIR}/w-ui-agent" ]; then
  PARTIAL_FAIL="1"
  MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "残留二进制: ${BIN_DIR}/w-ui-agent")"
fi
if [ "$TEARDOWN_BRUTAL_MODULE" = "true" ] && [ -f "$PROC_MODULES_PATH" ] && grep -qw '^brutal' "$PROC_MODULES_PATH" 2>/dev/null; then
  MANUAL_NOTES="$(append_unique_line "$MANUAL_NOTES" "brutal 内核模块当前仍被活跃连接占用，重启服务器后彻底释放")"
fi

echo ""
echo "================================================================"
if [ "$PARTIAL_FAIL" = "0" ]; then
  echo "  W-UI 卸载核实完成！(${MODE})"
else
  echo "  W-UI 卸载部分未完成，请核对下方提示！(${MODE})"
fi
echo "================================================================"
if [ -n "$MANUAL_NOTES" ]; then
  while IFS= read -r note; do
    [ -n "$note" ] && echo "  - ${note}"
  done <<EOF
$MANUAL_NOTES
EOF
fi
echo "================================================================"

if [ "$PARTIAL_FAIL" != "0" ]; then
  exit 2
fi
