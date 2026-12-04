#!/usr/bin/env bash
# Generate a ready-to-run SRT-CAM V4 node config.json for direct IP:port + password access.
# Safe by default: refuses to overwrite an existing config.json unless --force is passed.
set -euo pipefail
export PATH="${PATH}:/usr/sbin:/sbin"

NODE_ID="vps-1"
DISPLAY_NAME=""
REGION=""
PUBLIC_IP=""
LISTEN_PORT="8080"
USERNAME="admin"
PASSWORD=""
CLUSTER_TOKEN=""
OUT_DIR="deploy"
CAMD_IMAGE="${SRT_CAM_CAMD_IMAGE:-srt-camd:v4.0.2}"
FORCE=0
BRING_UP=0
TUNE_ONLY=0
NO_TUNE=0
DRY_RUN=0
SYSCTL_FILE="${SRT_CAM_SYSCTL_FILE:-/etc/sysctl.d/98-srt-cam.conf}"

usage() {
  cat <<'EOF'
Usage: bash scripts/init-node.sh [options]
  --node-id <id>          Node ID (default: vps-1)
  --name <label>          Display name (default: <node-id>)
  --region <label>        Server region label (e.g. Singapore, LosAngeles)
  --public-ip <ip>        Public IPv4 shown in console & SRT push/pull URLs
  --port <port>           HTTP listen port on 0.0.0.0 (default: 8080)
  --user <username>       Login username (default: admin)
  --password <password>   Login password (prompted if omitted)
  --cluster-token <tok>   Shared cluster token across VPS nodes (random if omitted)
  --out-dir <dir>         Output directory (default: deploy)
  --up                    Apply kernel network tuning, add UFW rules if active,
                          start all 10 native Rust SRT channels (srt-cam1..10), and launch srt-camd
  --tune-only             Only apply VPS kernel network tuning (UDP buffers + FQ/BBR)
                          without touching configs or running containers
  --no-tune               Skip kernel sysctl tuning during --up
  --dry-run               With --tune-only, print target sysctl config without modifying host
  --force                 Overwrite existing config.json
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --node-id) NODE_ID="$2"; shift 2 ;;
    --name) DISPLAY_NAME="$2"; shift 2 ;;
    --region) REGION="$2"; shift 2 ;;
    --public-ip) PUBLIC_IP="$2"; shift 2 ;;
    --port) LISTEN_PORT="$2"; shift 2 ;;
    --user) USERNAME="$2"; shift 2 ;;
    --password) PASSWORD="$2"; shift 2 ;;
    --cluster-token) CLUSTER_TOKEN="$2"; shift 2 ;;
    --out-dir) OUT_DIR="$2"; shift 2 ;;
    --up) BRING_UP=1; shift ;;
    --tune-only) TUNE_ONLY=1; shift ;;
    --no-tune) NO_TUNE=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    --force) FORCE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage; exit 1 ;;
  esac
done

run_priv() {
  if [[ "${EUID:-$(id -u)}" -eq 0 ]]; then
    "$@"
  elif command -v sudo >/dev/null 2>&1; then
    sudo "$@"
  else
    return 127
  fi
}

apply_kernel_tuning() {
  local strict="${1:-0}"
  local base_cfg
  base_cfg=$(cat <<'SYSCTL'
# srt-cam: kernel network tuning for multi-channel SRT/UDP relay and WAN console
# Raise socket buffer ceilings so SRT rcvbuf=33554432 takes effect without bloating defaults.
net.core.rmem_max = 33554432
net.core.wmem_max = 33554432
net.core.netdev_max_backlog = 16384
net.ipv4.udp_rmem_min = 16384
net.ipv4.udp_wmem_min = 16384
SYSCTL
)

  if [[ "$DRY_RUN" -eq 1 ]]; then
    echo "[srt-cam] DRY RUN -> ${SYSCTL_FILE}"
    printf '%s\n' "$base_cfg"
    if sysctl -n net.ipv4.tcp_available_congestion_control 2>/dev/null | grep -qw bbr \
      || modinfo tcp_bbr >/dev/null 2>&1; then
      echo "net.core.default_qdisc = fq"
      echo "net.ipv4.tcp_congestion_control = bbr"
    else
      echo "# (tcp_bbr unavailable in current kernel; FQ/BBR skipped)"
    fi
    return 0
  fi

  if [[ "${EUID:-$(id -u)}" -ne 0 ]] && ! command -v sudo >/dev/null 2>&1; then
    if [[ "$strict" -eq 1 ]]; then
      echo "[srt-cam] 错误：应用内核网络优化需要 root 权限，请使用 sudo bash scripts/init-node.sh --tune-only" >&2
      return 1
    fi
    echo "[srt-cam] 提示：当前非 root 且未安装 sudo，跳过内核网络优化（可稍后以 root 执行 bash scripts/init-node.sh --tune-only）。"
    return 0
  fi

  echo "[srt-cam] 正在应用 VPS 内核网络优化 (${SYSCTL_FILE})..."
  local full_cfg="$base_cfg"
  local bbr_enabled=0

  run_priv modprobe sch_fq 2>/dev/null || true
  run_priv modprobe tcp_bbr 2>/dev/null || true
  run_priv sysctl -w net.ipv4.tcp_congestion_control=bbr >/dev/null 2>&1 || true
  if [[ "$(sysctl -n net.ipv4.tcp_congestion_control 2>/dev/null || true)" == "bbr" ]]; then
    run_priv sysctl -w net.core.default_qdisc=fq >/dev/null 2>&1 || true
    if [[ "$(sysctl -n net.core.default_qdisc 2>/dev/null || true)" == "fq" ]]; then
      full_cfg+=$'\nnet.core.default_qdisc = fq\nnet.ipv4.tcp_congestion_control = bbr'
      bbr_enabled=1
    fi
  fi

  if ! run_priv mkdir -p "$(dirname "$SYSCTL_FILE")" \
    || ! printf '%s\n' "$full_cfg" | run_priv tee "$SYSCTL_FILE" >/dev/null \
    || ! run_priv sysctl -p "$SYSCTL_FILE" >/dev/null; then
    if [[ "$strict" -eq 1 ]]; then
      echo "[srt-cam] 错误：写入或加载 ${SYSCTL_FILE} 失败（部分容器化 VPS 如 OpenVZ/LXC 不允许修改宿主机 sysctl）。" >&2
      return 1
    fi
    echo "[srt-cam] 警告：无法写入/加载 ${SYSCTL_FILE}，将继续启动服务。"
    return 0
  fi

  local cur_rmem cur_wmem cur_backlog cur_qdisc cur_cc
  cur_rmem="$(sysctl -n net.core.rmem_max 2>/dev/null || echo '-')"
  cur_wmem="$(sysctl -n net.core.wmem_max 2>/dev/null || echo '-')"
  cur_backlog="$(sysctl -n net.core.netdev_max_backlog 2>/dev/null || echo '-')"
  cur_qdisc="$(sysctl -n net.core.default_qdisc 2>/dev/null || echo '-')"
  cur_cc="$(sysctl -n net.ipv4.tcp_congestion_control 2>/dev/null || echo '-')"
  echo "[srt-cam] 内核网络优化已生效：rmem_max=${cur_rmem}, wmem_max=${cur_wmem}, netdev_max_backlog=${cur_backlog}, qdisc=${cur_qdisc}, tcp_cc=${cur_cc}"
  if [[ "$cur_rmem" =~ ^[0-9]+$ && "$cur_rmem" -lt 33554432 ]]; then
    echo "[srt-cam] 提示：当前内核未允许调高 rmem_max（仍为 ${cur_rmem}），请确认使用 root 权限且非受限容器内核。" >&2
    if [[ "$strict" -eq 1 ]]; then
      return 1
    fi
  fi
  if [[ "$bbr_enabled" -ne 1 ]]; then
    echo "[srt-cam] 提示：当前内核未提供 tcp_bbr 模块，已跳过 BBR，仅应用 UDP 缓冲与队列优化。"
  fi
}

if [[ "$TUNE_ONLY" -eq 1 ]]; then
  apply_kernel_tuning 1
  if [[ "$DRY_RUN" -ne 1 ]]; then
    echo "[srt-cam] 说明：不中断现有转发容器；新建 TCP 连接与新建立的 SRT 通道将立即使用新内核参数。"
  fi
  exit 0
fi

if [[ -z "$DISPLAY_NAME" ]]; then
  DISPLAY_NAME="$NODE_ID"
fi

CONFIG_FILE="${OUT_DIR}/config.json"
EVENTS_FILE="${OUT_DIR}/event-sheet.json"

if [[ -f "$CONFIG_FILE" && "$FORCE" -ne 1 ]]; then
  echo "Refusing to overwrite existing ${CONFIG_FILE} (pass --force to replace)." >&2
  exit 1
fi

if [[ -z "$PASSWORD" ]]; then
  read -r -s -p "设置监控登录密码 (${USERNAME}，至少 8 位): " PASSWORD
  echo
  if [[ -z "$PASSWORD" ]]; then
    echo "错误：密码不能为空。" >&2
    exit 1
  fi
fi
if [[ ${#PASSWORD} -lt 8 ]]; then
  echo "错误：密码长度至少需要 8 位。" >&2
  exit 1
fi

gen_hex() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex 24
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import secrets; print(secrets.token_hex(24))'
  else
    head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'
  fi
}

SESSION_SECRET="$(gen_hex)"
if [[ -z "$CLUSTER_TOKEN" ]]; then
  CLUSTER_TOKEN="$(gen_hex)"
fi

HASH=""
if [[ -x "./bin/srt-camd" ]]; then
  HASH="$(./bin/srt-camd hash-password --password "$PASSWORD")"
elif command -v docker >/dev/null 2>&1 && docker image inspect "$CAMD_IMAGE" >/dev/null 2>&1; then
  HASH="$(docker run --rm "$CAMD_IMAGE" hash-password --password "$PASSWORD")"
else
  echo "错误：未找到 ./bin/srt-camd 或本地镜像 $CAMD_IMAGE，请先执行：" >&2
  echo "  docker build -f deploy/Dockerfile.camd -t $CAMD_IMAGE ." >&2
  exit 1
fi

mkdir -p "$OUT_DIR"

python3 - "$CONFIG_FILE" "$NODE_ID" "$DISPLAY_NAME" "$REGION" "$PUBLIC_IP" "$LISTEN_PORT" "$USERNAME" "$HASH" "$SESSION_SECRET" "$CLUSTER_TOKEN" <<'PY'
import json, sys

out_path, node_id, display_name, region, public_ip, port, username, pw_hash, sess_secret, cluster_tok = sys.argv[1:]
cfg = {
    "node_id": node_id,
    "display_name": display_name,
    "region": region,
    "public_ip": public_ip,
    "listen_addr": f"0.0.0.0:{port}",
    "docker_socket": "/var/run/docker.sock",
    "db_path": "/var/lib/srt-cam/telemetry.db",
    "retention_days": 7,
    "sample_interval_sec": 2,
    "cluster_token": cluster_tok,
    "is_primary_monitor": node_id == "vps-1",
    "auth": {
        "username": username,
        "password_hash": pw_hash,
        "session_secret": sess_secret,
        "cookie_secure": False,
    },
    "feishu": {
        "enabled": False,
        "webhook_url": "",
        "secret": "",
        "debounce_sec": 10,
        "cooldown_sec": 180,
        "watchdog_sec": 20,
        "dashboard_base_url": "",
    },
    "thresholds": {
        "min_flow_mbps": 0.1,
        "high_rtt_ms": 250,
        "high_loss_per_sample": 20,
        "high_retrans": 30,
        "high_nak_lost": 20,
        "udp_buf_drop_trigger": 10,
    },
    "peers": [],
    "previews": [],
}
with open(out_path, "w", encoding="utf-8") as f:
    json.dump(cfg, f, ensure_ascii=False, indent=2)
    f.write("\n")
PY

chmod 600 "$CONFIG_FILE"

if [[ ! -f "$EVENTS_FILE" && -f "deploy/event-sheet.example.json" ]]; then
  cp deploy/event-sheet.example.json "$EVENTS_FILE"
fi

if [[ "$OUT_DIR" == /* ]]; then
  MOUNT_SRC="$OUT_DIR"
else
  MOUNT_SRC="$PWD/${OUT_DIR}"
fi

if [[ "$BRING_UP" -eq 1 ]]; then
  if [[ "$NO_TUNE" -ne 1 ]]; then
    apply_kernel_tuning 0
  fi
  if command -v ufw >/dev/null 2>&1 && run_priv ufw status 2>/dev/null | grep -q '^Status: active'; then
    echo "[srt-cam] UFW 已启用，自动放行 10 路 SRT 端口 (UDP 20001:20010, 21001:21010) 及控制端口 (TCP ${LISTEN_PORT})"
    run_priv ufw allow 20001:20010/udp >/dev/null
    run_priv ufw allow 21001:21010/udp >/dev/null
    run_priv ufw allow "${LISTEN_PORT}/tcp" >/dev/null
  fi
  echo "[srt-cam] 启动全部 10 路原生 Rust SRT 中转通道 (srt-cam1..10)..."
  docker compose -f deploy/docker-compose.yml up -d --build
  run_priv mkdir -p /var/lib/srt-cam 2>/dev/null || mkdir -p /var/lib/srt-cam
  docker rm -f srt-camd >/dev/null 2>&1 || true
  docker run -d --name srt-camd --restart unless-stopped --network host \
    -v /var/run/docker.sock:/var/run/docker.sock \
    -v "${MOUNT_SRC}:/etc/srt-cam" \
    -v /var/lib/srt-cam:/var/lib/srt-cam \
    "$CAMD_IMAGE" --config /etc/srt-cam/config.json --events /etc/srt-cam/event-sheet.json >/dev/null
  echo "[srt-cam] 完成！全部 10 路原生通道及控制面 srt-camd 均已运行。"
fi

cat <<EOF
已生成配置文件：${CONFIG_FILE} (权限 600)
  - 节点 ID      : ${NODE_ID}
  - 访问方式     : http://${PUBLIC_IP:-<VPS_PUBLIC_IP>}:${LISTEN_PORT}
  - 登录账号     : ${USERNAME}
  - Cluster Token: ${CLUSTER_TOKEN}  (多台 VPS 互通时填相同 Token)

如需手动启动 10 路原生中转通道与控制台（或直接加 --up 参数一键拉起）：
  # 0. 应用 VPS 内核网络优化 (32MB UDP 缓冲上限 + 队列 + FQ/BBR)
  sudo bash scripts/init-node.sh --tune-only

  # 1. 启动全部 10 路原生 Rust SRT 引擎容器 (推流 UDP 20001-20010 / 拉流 UDP 21001-21010)
  docker compose -f deploy/docker-compose.yml up -d --build

  # 2. 如本机开启 UFW 防火墙，记得放行端口（云厂商安全组同样需要放行）
  ufw allow 20001:20010/udp && ufw allow 21001:21010/udp && ufw allow ${LISTEN_PORT}/tcp

  # 3. 启动控制面 srt-camd
  mkdir -p /var/lib/srt-cam
  docker run -d --name srt-camd --restart unless-stopped --network host \\
    -v /var/run/docker.sock:/var/run/docker.sock \\
    -v "${MOUNT_SRC}:/etc/srt-cam" \\
    -v /var/lib/srt-cam:/var/lib/srt-cam \\
    "$CAMD_IMAGE" --config /etc/srt-cam/config.json --events /etc/srt-cam/event-sheet.json
EOF
