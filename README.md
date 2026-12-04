# SRT-CAM V4 (V4.0.2)

部署在云服务器上的多路 SRT 点对点直播中转引擎与 Web 监看控制台。数据面基于 **Rust + Haivision `libsrt 1.5.4`**（启用 `ENABLE_BONDING=ON`）实现单进程零跳点对点转发，控制面（Go）通过本机回环 HTTP API 直接采集原生 `srt_bistats` 指标与按需 TS 预览流，支持 Makito X4、vMix、OBS、Larix 等标准 SRT 编/解码器接入。

> 历史 V2 归档基线保留在 Git 标签 `v2-final`（不再维护）。V4 已彻底移除 V1 Python 监控工具、Mode B UDP 透传及旧 `srt-live-transmit` 日志解析链路；旧版 `udp-passthrough` 配置不会被静默改写，请先使用 `srt-camd check-config --backup` 备份并明确迁移或回滚。

---

## 核心架构与特性

- **原生 Rust + `libsrt 1.5.4` 媒体引擎（`srt-engine/4.0.1`）**：单进程直接完成 `Ingest → 有界环形队列 → Egress` 点对点转发，彻底消除旧版中转容器内的本地 UDP 回环转发路径。
- **VPS 中转去向与收发数据校验**：单锁一致性快照独立统计 `rx_ok`、`tx_ok`、`tx_failed`、`queue_drop`、`reconnect_flush`、`shutdown_drop`、`queue_pending`、`inflight`（包数与字节数同步守恒：`RX = TX_OK + TX_FAILED + QUEUE_DROP + RECONNECT_FLUSH + SHUTDOWN_DROP + QUEUE_PENDING + INFLIGHT`），并将 `connect_errors_total`、`rx_errors_total` 与连接时清除旧数据严格区分。
- **原生双向 SRT Bonding 独立观测（`ingest_bonding` / `egress_bonding`）**：编译开启 `ENABLE_BONDING=ON`，直接对 `SRT_GROUP` 句柄调用非破坏性 `srt_bistats(group_id, clear=0)`，严格分层展示（1）应用层逻辑媒体流、（2）SRT 组级去重码率与组弃包、（3）各成员物理链路状态、RTT、码率与物理合计开销；出站显式声明 `remote_rcv_stats_status: "unsupported"`，不伪造远端解码器接收丢包。
- **零解码轻量 MPEG-TS 连续性（CC）检测与引擎内部耗时分布**：在收发主路径无阻塞检查 188 字节 MPEG-TS 头（`CC错`、`Sync`、`TEI`、合法单重复包、不连续标志、`0x1FFF` 空包），并记录本机引擎内部 `queue_wait` / `srt_send` / `ingest_to_egress` 的 `P50 / P95 / P99 / 窗口峰值 / 进程峰值` 与 `queue_peak`（无样本时显式返回 `N/A`，非端到端画面延迟）。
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

docker build -f deploy/Dockerfile.camd -t srt-camd:v4.0.2 .
bash scripts/init-node.sh --node-id vps-1 --port 8080 --up
```

执行脚本时按提示设置登录密码（至少 8 位），`--up` 会自动应用 VPS 内核网络优化（32 MB UDP 缓冲上限、网卡收包队列及 `fq + bbr`），放行 UFW 端口，构建并拉起全部 10 路原生 `srt-engine` 容器与控制面 `srt-camd`。完成后访问 `http://<服务器IP>:8080` 登录（默认用户名 `admin`）。

### 3. 升级与回滚

每个候选构建使用带提交号的本地镜像标签。升级前按现场手册备份十路引擎与控制面的在用镜像、Compose、配置和 SQLite，再核对 Image ID 后切换。

[升级与回滚步骤](docs/runbook.md#5-升级与回滚)

---

## 默认端口映射

推流端与拉流端默认均使用 **Caller** 模式接入（同时支持入站与出站各自独立启用原生 SRT Bonding Group）；在控制台「通道配置」或「工作台」可直接复制完整地址：

| 通道容器 | 入站推流（UDP） | 出站拉流（UDP） | 本机统计 / 预览接口（Loopback） |
|---|---|---|---|
| `srt-cam1` | `srt://<服务器IP>:20001` | `srt://<服务器IP>:21001` | `http://127.0.0.1:28001/v1/stats` |
| `srt-cam2` | `srt://<服务器IP>:20002` | `srt://<服务器IP>:21002` | `http://127.0.0.1:28002/v1/stats` |
| … | … | … | … |
| `srt-cam10` | `srt://<服务器IP>:20010` | `srt://<服务器IP>:21010` | `http://127.0.0.1:28010/v1/stats` |

> 建议将推拉两端的 SRT Latency 设置为往返时延（RTT）的 4 倍以上，作为缓冲配置起点。实际恢复结果取决于丢包、抖动与重传完成时间。

---

## 监控状态与指标说明

### 状态标签（分层解耦，不混报）

| 标签 | 含义 |
|---|---|
| `正常` | 本机转发有流量，当前可用遥测未见达到阈值的异常 |
| `待拉流` | 推流端已接入，尚未检测到拉流端连接（出站码率独立显示为 `0.00 Mb/s`） |
| `遥测未知` | 管理 API 不可达、通道样本缺失或原生引擎遥测过期。这些路径的媒体状态待确认 |
| `应用层异常` | 出现发送接口失败、已连接时队列丢弃、连接状态未知时丢弃、旧版未分类丢弃、连接或接收失败。等待拉流时队列丢弃和连接时清除旧数据单独展示。 |
| `信号波动` | SRT 组/协议层出现重传波动或 RTT 偏高 |
| `严重丢包` | SRT 接收或发送出现丢弃（Bonding 模式查看可用的组级丢弃） |
| `TS连续性异常` | 轻量 MPEG-TS 头检测发现 CC / Sync / TEI 异常（仅表示连续性异常，不等于精确丢包/丢帧数） |
| `成员异常` | SRT Bonding 物理成员断链或出现路径弃包。分别核对本机组级统计及远端接收状态 |
| `有可用路径` | 一条路径异常，另一条转发路径观测到正常入站和出站流量。`protected_by` 标识该路径 |
| `转发中断` | 所有配置路径均有已观测的通道未运行或无流证据 |
| `待机` | 容器运行中、未开启断流告警且当前无推流 |
| `已停止` | 流开关已关闭 |

### 已知边界与验证说明

- **转发和制作端观测**：管理 API 可达表示控制面在线，收发码率表示本机转发观测。出站 `tx_ok_pkts` 只统计本机 `libsrt` 接受发送的包，远端接收须独立确认。零 SRT 弃包只描述观测点与窗口内的协议计数。制作端实际切换和最终画面连续性均为未知，须在硬件接收和制作输出端验收。
- **硬件联调门槛**：V4.0.2 在隔离环境通过 `libsrt 1.5.4` 实际套接字集成测试、故障注入与 10 路并发基准测试；真实 Haivision Makito X4 编/解码器双向 Bonding 联调、跨网双 VPS 拔线演练及 72 小时稳定性拷机须在生产上线前完成。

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
