# 现场排障手册 — SRT-CAM V4 (V4.0.1)

## 1. 收到异常反馈后的首轮核查

1. 确认涉及的信号名称、节点（如 `vps-1`）与通道（如 `srt-cam1`），以及异常现象（黑屏、无信号、花屏、卡顿、断流）。
2. 检查容器与控制面状态：
   ```bash
   docker inspect -f '{{.State.Status}} restarts={{.RestartCount}}' srt-cam1
   docker logs --since 2m --tail 60 srt-cam1
   ```
3. 直接读取该通道原生引擎统计（只读，不修改 `sample_seq` 或清零计数器；`srt-cam1..10` 对应本机回环 `28001..28010`）：
   ```bash
   curl -s http://127.0.0.1:28001/v1/stats | jq .
   ```
4. 核对新鲜度与实例 ID：确认 `sampled_at_ms` 紧跟当前 UTC 毫秒时间，且 `instance_id` 未发生意外变更（变更即表示引擎进程重启）。

---

## 2. 关键指标判读（分层定位）

### 推流段（`ingest` 与 `ingest_bonding`）
- 在有效遥测下，`ingest.connected == false` 表示当前 VPS 未观测到入站会话，`ingest.mbps < 0.1` 表示入站码率低于默认阈值。检查发端及 VPS 入站端口（`UDP 20001..20010`）。
- `ingest.pkt_retrans_total` 增长但 `ingest.pkt_dropped_total == 0`：在有效采样窗口内观测到重传且本机 SRT 接收端未计入弃包。最终画面仍需在接收和制作输出端确认。
- `ingest.pkt_dropped_total` 增长：本机 SRT 入站累计弃包增加。排查链路丢包、抖动和延迟设置。可用 `4 × RTT` 作为缓冲配置起点，并在实际弱网条件下验证重传余量。
- **SRT Bonding 分层判读**：当 `ingest_bonding.enabled == true` 时：
  - `ingest.mbps` / `ingest_bonding.native_group.unique_mbps` 为**去重后逻辑媒体码率**；`ingest_bonding.path_total_mbps` 为**各物理成员码率合计**（双发 Broadcast 下约等于 2 倍媒体码率，属正常冗余开销）。
  - `ingest_bonding.native_group.group_drop_pkts_total` 记录本机组接收弃包。成员断链和成员弃包表示物理冗余能力下降。确认组级统计有效后再读取其结果。出站画面需由远端接收端确认。

### 中转节点、应用层守恒与内部耗时（`socket_buf` / `app` / `latency` / 宿主机 UDP）
- **VPS 中转去向与收发数据校验**：确认 `app.conservation_ok == true`（`pkt_imbalance == 0` 且 `byte_imbalance == 0`），满足：
  `rx_ok = tx_ok + tx_failed + queue_drop + reconnect_flush + shutdown_drop + queue_pending + inflight`。
- **`app.tx_failed_pkts` 或 `app.queue_drop_pkts` 增长**：查看 `app.last_error` 与 `app.queue_depth / app.queue_cap`（峰值 `queue_peak`），分别核对本机 SRT 发送失败和有界队列溢出。结合连接状态、发送错误与队列增长判断原因。
- **`app.reconnect_flush_pkts` 增长**：表示新拉流端接入时清空队列中过旧的历史积压包以追齐直播边缘，属于**正常保护行为**，不代表发送错误。
- **`app.connect_errors_total` / `app.rx_errors_total`**：分别记录出站建链失败（Caller 模式）与入站读包错误，与媒体发送失败 `tx_failed_pkts` 严格分离。
- **`latency`（`queue_wait` / `srt_send` / `ingest_to_egress`）**：仅代表本机转发引擎内部排队与 `srt_sendmsg2` 调用耗时（约 10 秒滚动窗口，区间无样本时显示 `N/A`，进程峰值独立保留），**不代表端到端网络延迟或玻璃到玻璃画面延迟**。
- **`socket_buf.capped == true`**：宿主机内核 `net.core.rmem_max` 或 `net.core.wmem_max` 小于引擎申请的 32 MB。执行：
  ```bash
  sudo bash scripts/init-node.sh --tune-only
  ```
- **宿主机内核 UDP 溢出**：`UDPRcvbufErrors` 是宿主机计数。通道同时有丢包、限幅或 TS 连续性异常时，控制台提示联合排查。具体连接需要额外证据：
  ```bash
  grep '^Udp:' /proc/net/snmp
  ss -uanmp | grep -E ':(20001|21001)[[:space:]]'
  ```

### MPEG-TS 连续性检测（`ingest_ts` / `egress_ts`）
- 引擎在主路径零解码检查 188 字节 MPEG-TS 头，输出 `cc_errors_total`、`sync_errors_total`、`tei_errors_total`、`duplicate_packets_total`、`discontinuity_events_total`、`active_pids`、`has_ts_lock`。
- **排障定位法**：
  - `ingest_ts.cc_errors_total` 增长：VPS 入站观测到连续性异常。对齐编码器输出与 SRT 丢包、重传、弃包的时间，定位异常来源。
  - `ingest_ts.cc_errors_total == 0` 但 `egress_ts.cc_errors_total` 增长：对齐应用队列、重连清空、发送错误与 TS 采样窗口，检查入站与本机出站观测之间的差异。
  - CC 计数器以 4-bit（0–15）循环。单凭 CC 异常只能确认对应观测点存在 TS 序列异常，定位网络故障和量化丢帧需要额外证据。

### 拉流段（`egress` 与 `egress_bonding`）
- `egress.connected == false` 且 `egress.mbps == 0`（同时 `ingest.mbps > 0`）：VPS 有入站流量且当前未观测到出站连接（控制台显示「待拉流」）。核对收端连接状态与配置。
- `egress.remote_rcv_stats_status == "unsupported"`：出站侧 `app.tx_ok_pkts` 只确认本机 `libsrt` 接受发送。出站丢包和弃包为本机协议视角。远端接收、解码质量和最终输出须在收端单独核验。
- 如同时启用了出站 Bonding（`egress_bonding.enabled == true`），`egress_bonding` 与 `ingest_bonding` 完全独立展示，互不覆盖。

---

### 跨节点监看与主备路径

- 管理接口不可达、快照过期或通道样本缺失时，媒体状态待确认。通过独立路径核对该节点的本机统计与实际收流。
- 节点在线表示管理接口有响应。备路通流需要有效的入站和出站观测。一路异常时，`protected_by` 只标识观测到正常收发的转发路径，反映当前转发侧的保护能力。制作端切换与最终画面连续性保持未知，需独立核对硬件收端以及制作输出。

## 3. 安全抓包诊断（按单通道）

```bash
# 检查 srt-cam1 入站推流 UDP（默认 20001）
sudo timeout -s INT 10 tcpdump -ni any -l -c 30 'udp and port 20001'

# 检查 srt-cam1 出站拉流 UDP（默认 21001）
sudo timeout -s INT 10 tcpdump -ni any -l -c 30 'udp and port 21001'

# 检查预览旁路与视频流存活状态
curl -s http://127.0.0.1:28001/v1/healthz | jq .
```

> 若服务器本机存在代理或隧道，入站/出站流量可能出现在 `lo` 接口，控制台会自动标记 `LO` 提示，排查时请勿仅在公网网卡抓取。

---

## 4. 上播前与生产上线验收清单

1. 执行 `srt-camd check-config --config /etc/srt-cam/config.json --events /etc/srt-cam/event-sheet.json --backup` 完成配置备份与无旧 Mode B 核验。
2. 执行 `sudo bash scripts/init-node.sh --tune-only`，确认 `rmem_max` 与 `wmem_max` 均为 `33554432`，控制台各通道显示 `缓冲 32 MB ✓`。
3. 确认防火墙与云厂商安全组已放行 `UDP 20001–20010`、`UDP 21001–21010` 及控制台 TCP 端口。
4. 使用真实 **Haivision Makito X4** 编/解码器完成推拉流压测与双向 SRT Bonding 拔线切换验证，对齐本机守恒、SRT 弃包、应用发送与队列计数、TS CC、收端解码质量及制作输出记录。独立记录切换时间与实际画面连续性。
5. 完成 72 小时连续稳定性拷机与双 VPS 跨网主备切换演练，核对内存、遥测及最终输出表现，并保留在用回滚镜像。

## 5. 升级与回滚

使用隔离环境先验证以下步骤。更新控制面时保持媒体容器运行。切换媒体引擎会重新建立对应的 SRT 会话，应安排维护窗口。

### 保存当前可用版本

在仓库根目录指定当前在用的 Compose、配置目录、宿主机 SQLite 路径和一个新的备份目录。脚本要求十路引擎使用同一 Image ID，保存两套镜像及其实际 ID，并通过 SQLite 在线备份保存主库和 WAL 中已提交的数据。备份包含运行配置，应按原配置权限保管。

```bash
bash scripts/backup-deployment.sh deploy/docker-compose.yml deploy \
  /var/lib/srt-cam/telemetry.db /var/backups/srt-cam-before-v4.0.1
```

### 构建并切换候选

```bash
candidate=$(git rev-parse --short=12 HEAD)
export SRT_CAM_ENGINE_IMAGE="local-srt-engine:v4.0.1-$candidate"
export SRT_CAM_CAMD_IMAGE="srt-camd:v4.0.1-$candidate"
docker compose -f deploy/docker-compose.yml build srt-cam1
docker build -f deploy/Dockerfile.camd -t "$SRT_CAM_CAMD_IMAGE" .
docker image inspect --format '{{.ID}}' "$SRT_CAM_ENGINE_IMAGE" "$SRT_CAM_CAMD_IMAGE"
docker run --rm -v "$PWD/deploy:/etc/srt-cam:ro" "$SRT_CAM_CAMD_IMAGE" \
  check-config --config /etc/srt-cam/config.json --events /etc/srt-cam/event-sheet.json
```

先使用原有卷、配置参数和网络选项重新启动控制面，检查新控制面能读取旧引擎。进入维护窗口后运行 `docker compose -f deploy/docker-compose.yml up -d --no-build --pull never`。用 `docker inspect --format '{{.Name}} {{.Image}} {{.State.Status}}'` 逐个核对十路容器实际镜像 ID、运行状态，并用本机 `/v1/stats` 核对引擎版本。继续检查双向媒体和历史查询。

### 切回保存的镜像与数据

1. 保留候选数据库的独立备份，停止候选控制面。保留当前数据库及其 WAL、SHM 文件，或使用一个全新的宿主机数据目录恢复 `telemetry.db`。避免把旧库与候选的 WAL、SHM 文件混放。
2. 执行 `docker image load -i "$backup/images.tar"`，再核对 `$backup/images.env` 内记录的两个标签与 ID。恢复同一目录中的 `config.json` 和 `event-sheet.json`，并按配置的数据库路径挂载恢复后的目录。
3. 同时加载备份中的 `compose.yml` 与 `compose.rollback.yml`。执行 `docker compose -f "$backup/compose.yml" -f "$backup/compose.rollback.yml" config --images`，确认十路都指向备份标签。使用原部署的 Compose 项目名，执行同样两个 `-f` 参数的 `up -d --no-build --pull never`，再从备份标签启动控制面。
4. 核对 Image ID、版本、十路状态、历史查询和实际收流。为再次升级保留独立备份，并重新验证候选 Image ID。

自动化 Docker 验收覆盖十路引擎的镜像 ID 和健康检查，以及控制面、配置、SQLite 的保存和恢复。FFmpeg 实际收流每次只验证一个测试通道，回滚和再升级后分别复核。控制面重启期间的同实例继续收流也以单通道验证。

### 历史统计口径

降采样点的时间为区间标签。区间内增量求和，码率取有效样本均值，RTT 和短时弃包峰值取最大值。连接状态、实例、成员、队列积压及延迟直方图摘要来自区间最后一次观测。故障码、层和摘要来自同一条最高严重度记录，严重度相同时采用最新记录。接口通过 `timeline_bucket` 返回样本数、有效采样数、最后观测和故障时间，以及区间内是否见到实例变化。

`app_conservation_ok` 记录引擎观测时的一致性校验。分析区间收发时，需计入从区间开始到结束的队列及在途变化。延迟百分位表示代表样本的滚动窗口，不能跨区间平均。

### 隔离负载对照

在隔离 Linux 主机以同一份 `libsrt 1.5.4` 构建 V4.0.0 与候选版的 release 可执行文件。对照脚本在同一主机依次运行两版，使用相同的发送、接收与采集程序。报告目录包含可执行文件 SHA‑256、主机配置、每通道原始 JSONL 和日志。

```bash
SRT_BENCH_CHANNELS=10 SRT_BENCH_MBPS=20 SRT_BENCH_SECONDS=1800 \
  bash tests/compare-load.sh /path/to/v400/srt-engine /path/to/candidate/srt-engine ./load-20m-rep1
```

分别用 10 Mb/s 与 20 Mb/s，每个负载运行三次，中间一轮设置 `SRT_BENCH_ORDER=candidate-first`。用 `SRT_BENCH_PREVIEW=1` 开启原始 HTTP TS 预览读取。该负载覆盖字节读取，FFmpeg 解码性能需要独立测试。用 `SRT_BENCH_STATS_MS` 调整客户端采样间隔。逐包比对有效载荷和顺序，并保留 CPU、RSS、统计 API 大小与耗时、应用层计数及延迟样本。CI 的短跑只验证脚本和计数口径。

### V4.0.2 工作台取证

- 先检查「推流端 → VPS」和「VPS → 拉流端」。待拉流时，核对接收侧连接，并在「VPS 中转去向」查看「等待拉流时队列丢弃」。另有「已连接时队列丢弃」、「连接状态未知时丢弃」、「连接时清除旧数据」和未分类的旧数据。「本机发送提交成功」表示 VPS 已交给本机 SRT 发送接口。远端实际收流和画面需在接收端确认。
- 历史区间出现缺测时，保留已观测的 SRT 和 TS 数据，优先显示已发现的错误。Bonding 的组级丢弃按入站和出站分别累计，物理线路统计留在高级详情。只有普通 SRT 的可比统计覆盖整个汇总窗口时才展示百分比。「VPS 中转去向」显示实际采样边界，所选范围只覆盖一部分时明确标注。
- 比例条以区间收到的媒体消息加上区间开始积压为分母。区间结束仍在队列或发送接口内的数据仍有独立去向。缺失首尾观测、实例变化或区间采样断开时，保留已知数据并标为区间数据不完整。
- 当前队列来自当前快照。队列峰值标明为启动以来。VPS 内部的 P50/P95/P99 和窗口最大值来自引擎滚动样本，启动以来最大值单独显示。
- 采样、获取和存储时间可在高级统计中查看。数据年龄表示采样到获取的时间差。旧引擎的旧连接字段仍表示成功连接数，无法获取的实际重连保持 N/A。
- 计数校验检查本机应用层消息和字节去向。外部接收和制作端连续性以真实收端证据为准。
