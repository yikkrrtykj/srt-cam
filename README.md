# SRT-CAM V4 (V4.0.1)

部署在云服务器上的多路 SRT 点对点直播中转引擎与 Web 监看控制台。数据面基于 **Rust + Haivision `libsrt 1.5.4`**（启用 `ENABLE_BONDING=ON`）实现单进程零跳点对点转发，控制面（Go）通过本机回环 HTTP API 直接采集原生 `srt_bistats` 指标与按需 TS 预览流，支持 Makito X4、vMix、OBS、Larix 等标准 SRT 编/解码器接入。

> 历史 V2 归档基线保留在 Git 标签 `v2-final`（不再维护）。V4 已彻底移除 V1 Python 监控工具、Mode B UDP 透传及旧 `srt-live-transmit` 日志解析链路；旧版 `udp-passthrough` 配置不会被静默改写，请先使用 `srt-camd check-config --backup` 备份并明确迁移或回滚。

---

## 核心架构与特性

- **原生 Rust + `libsrt 1.5.4` 媒体引擎（`srt-engine/4.0.1`）**：单进程直接完成 `Ingest → 有界环形队列 → Egress` 点对点转发，彻底消除旧版中转容器内的本地 UDP 回环转发路径。
- **应用层收发严格守恒闭环**：单锁一致性快照独立统计 `rx_ok`、`tx_ok`、`tx_failed`、`queue_drop`、`reconnect_flush`、`shutdown_drop`、`queue_pending`、`inflight`（包数与字节数同步守恒：`RX = TX_OK + TX_FAILED + QUEUE_DROP + RECONNECT_FLUSH + SHUTDOWN_DROP + QUEUE_PENDING + INFLIGHT`），并将 `connect_errors_total`、`rx_errors_total` 与正常重连追直播清空严格区分。
- **原生双向 SRT Bonding 独立观测（`ingest_bonding` / `egress_bonding`）**：编译开启 `ENABLE_BONDING=ON`，直接对 `SRT_GROUP` 句柄调用非破坏性 `srt_bistats(group_id, clear=0)`，严格分层展示（1）应用层逻辑媒体流、（2）SRT 组级去重码率与组弃包、（3）各成员物理链路状态、RTT、码率与物理合计开销；出站显式声明 `remote_rcv_stats_status: "unsupported"`，不伪造远端解码器接收丢包。
- **零解码轻量 MPEG-TS 连续性（CC）检测与引擎内部耗时分布**：在收发主路径无阻塞检查 188 字节 MPEG-TS 头（`CC错`、`Sync`、`TEI`、合法单重复包、不连续标志、`0x1FFF` 空包），并记录本机引擎内部 `queue_wait` / `srt_send` / `ingest_to_egress` 的 `P50 / P95 / P99 / Max` 与 `queue_peak`（无样本时显式返回 `N/A`，非端到端画面延迟）。
- **只读 `/v1/stats`、实例 ID 与新鲜度追踪**：每个引擎进程生成唯一 `instance_id`，`GET /v1/stats` 严格只读无副作用；控制面记录 `sampled_at_ms` / `fetched_at_ms` / `stored_at_ms`，自动标记过期统计（`STATS_STALE`），SQLite 历史降采样同时保留精确分子/分母总和与短窗突发峰值。
- **内核 Socket 缓冲真实生效核验与按需预览**：回读 `SRTO_UDP_RCVBUF` / `SRTO_UDP_SNDBUF` 真实生效值；主路径内联解析 MPEG-TS 视频 PTS 计量准确帧率（保留两位小数如 `59.94 fps`），仅在浏览器观看监控墙时通过 `/v1/ts` 旁路按需抓帧，无人观看零解码开销。
- **通道容器隔离与多画面监看墙**：默认 10 个独立容器（`srt-cam1` – `srt-cam10`），支持无边框全屏上屏、5 分钟至 24 小时历史曲线、多 VPS 主备聚合与飞书群机器人告警；发端与收端硬件设备（如内网 Makito X4）保持独立，无需 VPS 反向控制。

---

## 快速部署（Docker）

适用于已安装 Docker 的 Ubuntu / Debian 服务器（宿主机无需安装 Rust、Go 或 Node.js）。

### 1. 放行防火墙端口

| 端口 | 协议 | 用途 |
|---|---|---|
| `8080`（可自定义） | TCP | Web 控制台访问 |
| `20001` – `20010` | UDP | 10 路 SRT 入站推流端口 |
| `21001` – `21010` | UDP | 10 路 SRT 出站拉流端口 |

> 各通道内部统计与预览接口 `127.0.0.1:28001` – `28010` 仅监听回环地址，无需对外开放。

### 2. 编译镜像并初始化启动

```bash
git clone https://github.com/yikkrrtykj/srt-cam.git
cd srt-cam

docker build -f deploy/Dockerfile.camd -t srt-camd:v4.0.1 .
bash scripts/init-node.sh --node-id vps-1 --port 8080 --up
```

执行脚本时按提示设置登录密码（至少 8 位），`--up` 会自动应用 VPS 内核网络优化（32 MB UDP 缓冲上限、网卡收包队列及 `fq + bbr`），放行 UFW 端口，构建并拉起全部 10 路原生 `srt-engine` 容器与控制面 `srt-camd`。完成后访问 `http://<服务器IP>:8080` 登录（默认用户名 `admin`）。

### 3. 从旧版安全升级（含配置备份与回滚保留）

> **重要**：切换前请保留现有旧版镜像（如 `srt-camd:v4` / `srt-engine:v4` 或 `v2-final` 对应镜像），在完成真实硬件联调前切勿执行 `docker image prune`。

```bash
cd ~/srt-cam && git pull --ff-only

# 0. 构建新控制面镜像并先做非破坏性配置校验与备份（不改写原文件）
docker build -f deploy/Dockerfile.camd -t srt-camd:v4.0.1 .
docker run --rm -v "$PWD/deploy:/etc/srt-cam" srt-camd:v4.0.1 \
  check-config --config /etc/srt-cam/config.json --events /etc/srt-cam/event-sheet.json --backup

# 1. 确保宿主机内核 UDP 缓冲上限已调至 32 MB（不中断现有容器）
sudo bash scripts/init-node.sh --tune-only

# 2. 更新控制面（不中断转发通道；SQLite 表结构自动幂等升级）
docker rm -f srt-camd
docker run -d --name srt-camd --restart unless-stopped --network host \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$PWD/deploy:/etc/srt-cam" \
  -v /var/lib/srt-cam:/var/lib/srt-cam \
  srt-camd:v4.0.1 --config /etc/srt-cam/config.json --events /etc/srt-cam/event-sheet.json

# 3. 在维护窗口切换 10 路转发容器至 V4.0.1 原生 Rust 引擎
docker compose -f deploy/docker-compose.yml up -d --build
```

### 4. 回滚指引

- **回滚至 V4.0.0**：切回 `srt-camd:v4` 镜像启动控制面，并切回上一提交后重新执行 `docker compose -f deploy/docker-compose.yml up -d --no-build`（V4.0.1 新增 SQLite 列均有默认值，向前兼容）。
- **回滚至 V2 归档基线**：若仍依赖已退役的 Mode B UDP 透传，请检出 Git 标签 `v2-final` 并恢复备份的 `event-sheet.json.bak.*`。

---

## 默认端口映射

推流端与拉流端默认均使用 **Caller** 模式接入（同时支持入站与出站各自独立启用原生 SRT Bonding Group）；在控制台「通道配置」或「工作台」可直接复制完整地址：

| 通道容器 | 入站推流（UDP） | 出站拉流（UDP） | 本机统计 / 预览接口（Loopback） |
|---|---|---|---|
| `srt-cam1` | `srt://<服务器IP>:20001` | `srt://<服务器IP>:21001` | `http://127.0.0.1:28001/v1/stats` |
| `srt-cam2` | `srt://<服务器IP>:20002` | `srt://<服务器IP>:21002` | `http://127.0.0.1:28002/v1/stats` |
| … | … | … | … |
| `srt-cam10` | `srt://<服务器IP>:20010` | `srt://<服务器IP>:21010` | `http://127.0.0.1:28010/v1/stats` |

> 建议将推拉两端的 SRT Latency 设置为往返时延（RTT）的 4 倍以上，以保证丢包重传余量。

---

## 监控状态与指标说明

### 状态标签（分层解耦，不混报）

| 标签 | 含义 |
|---|---|
| `正常` | 推流与拉流稳定传输，无明显丢包、应用层错误、TS 连续性异常或高延迟 |
| `待拉流` | 推流端已接入，尚未检测到拉流端连接（出站码率独立显示为 `0.00 Mb/s`） |
| `遥测过期` | 原生引擎 `sampled_at_ms` 滞后超过阈值，不会伪装为“0 丢包正常” |
| `应用层异常` | 出现出站发送失败、队列溢出、连接失败或接收错误（正常重连追直播清空不触发告警） |
| `信号波动` | SRT 组/协议层出现重传波动或 RTT 偏高 |
| `严重丢包` | 存在超过缓冲窗口的未恢复弃包（Bonding 模式下以组级未恢复弃包为准） |
| `TS连续性异常` | 轻量 MPEG-TS 头检测发现 CC / Sync / TEI 异常（仅表示连续性异常，不等于精确丢包/丢帧数） |
| `成员异常` | SRT Bonding 单条物理成员链路断开或路径弃包，但组级逻辑传输仍由冗余链路保护（组弃包为 0） |
| `备路接管` | 主备双路信号中一路异常，另一路正常在线 |
| `信号中断` | 已开启断流告警且当前无信号或通道异常 |
| `待机` | 容器运行中、未开启断流告警且当前无推流 |
| `已停止` | 流开关已关闭，转发容器处于停止状态 |

### 已知边界与验证说明

- **远端解码器接收统计**：出站侧 `tx_ok_pkts` 仅表示本机 `libsrt` 已接受发送，SRT 发端无法获知远端解码器内部真实播放/解码丢包，因此出站显式标记 `remote_rcv_stats_status: "unsupported"`。
- **硬件联调门槛**：V4.0.1 已通过本地 `libsrt 1.5.4` 实网集成测试、故障注入与 10 路并发基准测试；真实 Haivision Makito X4 编/解码器双向 Bonding 联调、跨网双 VPS 拔线演练及 72 小时稳定性拷机须在生产上线前完成。

---

## 常用运维与本地开发

```bash
# 查看转发容器与控制面运行状态
docker ps --filter "name=srt-"

# 直接查看通道原生 JSON 统计（只读，含 instance_id、app 守恒、ingest/egress_bonding、ingest/egress_ts、latency）
curl -s http://127.0.0.1:28001/v1/stats | jq .

# 查看指定通道与控制面日志
docker logs --since 2m --tail 60 srt-cam1
docker logs --tail 60 srt-camd

# 单独补跑宿主机内核调优（不中断转发容器）
sudo bash scripts/init-node.sh --tune-only

# 本地测试（Shell + Go + Rust）与演示模式
make test
make demo
```

---

## 补充文档

- **现场排障手册**：[`docs/runbook.md`](docs/runbook.md)
- **HTTPS 反向代理参考**：[`deploy/Caddyfile.example`](deploy/Caddyfile.example)
- **systemd 服务配置参考**：[`deploy/srt-camd.service`](deploy/srt-camd.service)
- **配置文件示例**：[`deploy/config.example.json`](deploy/config.example.json)、[`deploy/event-sheet.example.json`](deploy/event-sheet.example.json)
