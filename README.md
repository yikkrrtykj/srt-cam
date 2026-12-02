# SRT-CAM V4

部署在云服务器上的多路 SRT 点对点直播中转引擎与 Web 监看控制台。数据面基于 **Rust + Haivision `libsrt 1.5.4`**（启用 `ENABLE_BONDING=ON`）实现单进程零跳点对点转发，控制面（Go）通过本机回环 HTTP API 直接采集原生 `srt_bistats` 指标与按需 TS 预览流，支持 Makito X4、vMix、OBS、Larix 等标准 SRT 编/解码器接入。

> 历史 V2 归档基线保留在 Git 标签 `v2-final`（不再维护）。V4 已彻底移除 V1 Python 监控工具、Mode B UDP 透传及旧 `srt-live-transmit` 日志解析链路。

---

## 核心架构与特性

- **原生 Rust + `libsrt 1.5.4` 媒体引擎（`srt-engine`）**：单进程直接完成 `Ingest → 有界环形队列 → Egress` 点对点转发，彻底消除旧版中转容器内的本地 UDP 回环转发路径。
- **通道容器隔离**：默认运行 10 个独立转发容器（`srt-cam1` – `srt-cam10`），单通道重置或更新控制面 `srt-camd` 均不中断其他在播信号。
- **原生 SRT Bonding 支持**：编译开启 `ENABLE_BONDING=ON`，通过 `SRTO_GROUPCONNECT=1` 支持发端/收端原生 `SRT_GROUP`（`broadcast` 双发合流 / `backup` 主备无缝切换），并在控制台实时展示各成员链路状态、RTT、码率与丢包。
- **零日志抓取与严格独立计数**：控制面直接请求各引擎本机回环接口 `GET http://127.0.0.1:28001..28010/v1/stats` 获取单调递增累计统计（含 `sample_seq` 重启检测），入站与出站统计严格独立，出站每次 `srt_sendmsg2` 均检查返回值并记录独立应用层成功包、发送错误与队列丢包。
- **内核 Socket 缓冲真实生效核验**：引擎启动并建立会话后自动回读 `SRTO_UDP_RCVBUF` / `SRTO_UDP_SNDBUF` 实际生效值，若被宿主机 `rmem_max` / `wmem_max` 截断，控制台立即标黄告警并提示执行内核调优。
- **内联 B 帧安全 PTS 帧率计量与按需预览**：在主路径内联解析 MPEG-TS 视频 PTS 计算准确实时帧率（如 `59.94 fps`），仅在浏览器打开监控页面时通过 `/v1/ts` 零拷贝旁路抓帧，无人查看时零解码开销。
- **多画面监看墙与分层排障**：支持无边框全屏上屏（`1×1` 至 `4×4` 自适应）、5 分钟至 24 小时历史曲线、多 VPS 主备聚合与飞书群机器人告警。发端与收端硬件设备（如内网 Makito X4）保持独立，无需 VPS 反向控制。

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

docker build -f deploy/Dockerfile.camd -t srt-camd:v4 .
bash scripts/init-node.sh --node-id vps-1 --port 8080 --up
```

执行脚本时按提示设置登录密码（至少 8 位），`--up` 会自动应用 VPS 内核网络优化（32 MB UDP 缓冲上限、网卡收包队列及 `fq + bbr`），放行 UFW 端口，构建并拉起全部 10 路原生 `srt-engine` 容器与控制面 `srt-camd`。完成后访问 `http://<服务器IP>:8080` 登录（默认用户名 `admin`）。

### 3. 从旧版升级或更新服务

```bash
cd ~/srt-cam && git pull --ff-only

# 1. 确保宿主机内核 UDP 缓冲上限已调至 32 MB（不中断现有容器）
sudo bash scripts/init-node.sh --tune-only

# 2. 更新控制面（不中断转发通道）
docker build -f deploy/Dockerfile.camd -t srt-camd:v4 .
docker rm -f srt-camd
docker run -d --name srt-camd --restart unless-stopped --network host \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$PWD/deploy:/etc/srt-cam" \
  -v /var/lib/srt-cam:/var/lib/srt-cam \
  srt-camd:v4 --config /etc/srt-cam/config.json --events /etc/srt-cam/event-sheet.json

# 3. 在维护窗口将 10 路转发容器切换至 V4 原生 Rust 引擎
docker compose -f deploy/docker-compose.yml up -d --build
```

---

## 默认端口映射

推流端与拉流端默认均使用 **Caller** 模式接入（同时支持发端以原生 SRT Bonding Group 推入同一入站端口）；在控制台「通道配置」或「工作台」可直接复制完整地址：

| 通道容器 | 入站推流（UDP） | 出站拉流（UDP） | 本机统计 / 预览接口（Loopback） |
|---|---|---|---|
| `srt-cam1` | `srt://<服务器IP>:20001` | `srt://<服务器IP>:21001` | `http://127.0.0.1:28001/v1/stats` |
| `srt-cam2` | `srt://<服务器IP>:20002` | `srt://<服务器IP>:21002` | `http://127.0.0.1:28002/v1/stats` |
| … | … | … | … |
| `srt-cam10` | `srt://<服务器IP>:20010` | `srt://<服务器IP>:21010` | `http://127.0.0.1:28010/v1/stats` |

> 建议将推拉两端的 SRT Latency 设置为往返时延（RTT）的 4 倍以上，以保证丢包重传余量。

---

## 监控状态与指标说明

### 状态标签

| 标签 | 含义 |
|---|---|
| `正常` | 推流与拉流稳定传输，无明显丢包、队列溢出或高延迟 |
| `待拉流` | 推流端已接入，尚未检测到拉流端连接（出站码率独立显示为 `0.00 Mb/s`） |
| `信号波动` | 链路存在重传丢包、出站发送错误/队列弃包或 RTT 偏高 |
| `严重丢包` | 存在超过缓冲窗口的未恢复弃包，接收端画面可能卡顿或花屏 |
| `备路接管` | 主备双路信号中一路异常，另一路正常在线 |
| `信号中断` | 已开启断流告警且当前无信号或通道异常 |
| `待机` | 容器运行中、未开启断流告警且当前无推流 |
| `已停止` | 流开关已关闭，转发容器处于停止状态 |

### V4 原生引擎观测项

- **缓冲核验标签**：显示内核实际生效 UDP 缓冲（如 `缓冲 32 MB ✓`）；若宿主机 `rmem_max`/`wmem_max` 偏小导致截断，显示黄色 `缓冲受限`。
- **应用层出站发送与队列**：独立统计 `srt_sendmsg2` 成功包数、发送错误次数、有界队列溢弃包数与实时队列深度（如 `2/512`）。
- **SRT Bonding 成员链路**：当对端启用原生 `SRT_GROUP` 连接时，自动展示每个成员的链路状态（`传输中`/`待命`/`断开`）、来源 IP、权重、码率、RTT 与丢包/弃包计数。

---

## 常用运维与本地开发

```bash
# 查看转发容器与控制面运行状态
docker ps --filter "name=srt-"

# 直接查看通道原生 JSON 统计（含 socket_buf、app、bonding_members）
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
