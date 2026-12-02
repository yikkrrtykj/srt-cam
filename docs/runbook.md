# 现场排障手册 — SRT-CAM V4

## 1. 收到异常反馈后的首轮核查

1. 确认涉及的信号名称、节点（如 `vps-1`）与通道（如 `srt-cam1`），以及异常现象（黑屏、无信号、花屏、卡顿、断流）。
2. 检查容器与控制面状态：
   ```bash
   docker inspect -f '{{.State.Status}} restarts={{.RestartCount}}' srt-cam1
   docker logs --since 2m --tail 60 srt-cam1
   ```
3. 直接读取该通道原生引擎统计（`srt-cam1..10` 对应本机回环 `28001..28010`）：
   ```bash
   curl -s http://127.0.0.1:28001/v1/stats | jq .
   ```

---

## 2. 关键指标判读（分层定位）

### 推流段（`ingest`）
- `ingest.connected == false` 或 `ingest.mbps < 0.1`：发端编码器（如现场 Makito X4 / vMix）未连通当前 VPS 的入站端口（`UDP 20001..20010`）。
- `ingest.pkt_retrans_total` 增长但 `ingest.pkt_dropped_total == 0`：网络有抖动，但 SRT ARQ 重传已成功救回，未产生画面损坏。
- `ingest.pkt_dropped_total` 增长：发端到 VPS 丢包已超过 `ingest.tsbpd_ms` 缓冲窗口。检查发端网络质量，并确认 SRT Latency ≥ `4 × RTT`。
- `ingest.is_bonding == true`：查看 `ingest.bonding_members[]` 中各成员链路的 `status`（`running`/`idle`/`broken`）、`rtt_ms` 与 `pkt_dropped_total`，可精确定位单条运营商线路劣化。

### 中转节点与应用层队列（`socket_buf` / `app` / 宿主机 UDP）
- `socket_buf.capped == true`：宿主机内核 `net.core.rmem_max` 或 `net.core.wmem_max` 小于引擎申请的 32 MB，高码率突发时易产生内核丢包。立即执行：
  ```bash
  sudo bash scripts/init-node.sh --tune-only
  ```
  > 注：新参数对后续新建的 SRT 会话立即生效，如需当前通道立即应用可在维护窗口重置该通道容器。
- `app.send_err_pkts` 或 `app.queue_drop_pkts` 增长：查看 `app.last_error` 与 `app.queue_depth / app.queue_cap`，说明出站拉流端消费阻塞或下行链路严重拥塞，导致有界环形队列发生背压弃包（入站不受影响，不会反向拖死发端）。
- 检查宿主机内核级 UDP 缓冲溢出：
  ```bash
  grep '^Udp:' /proc/net/snmp
  ss -uanmp | grep -E ':(20001|21001)[[:space:]]'
  ```

### 拉流段（`egress`）
- `egress.connected == false` 且 `egress.mbps == 0`（同时 `ingest.mbps > 0`）：发端推流正常，接收端解码器未连接或拉流地址/端口/密码不匹配（控制台显示「待拉流」）。
- `egress.pkt_dropped_total` 或 `egress.pkt_nak_total` 持续增长：VPS 至收端网络存在丢包或带宽不足；入站与出站为完全独立的两个 SRT 会话，请分别排查两段网络。

---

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

## 4. 上播前验收清单

1. 执行 `sudo bash scripts/init-node.sh --tune-only`，确认 `rmem_max` 与 `wmem_max` 均为 `33554432`，控制台各通道显示 `缓冲 32 MB ✓`。
2. 确认防火墙与云厂商安全组已放行 `UDP 20001–20010`、`UDP 21001–21010` 及控制台 TCP 端口。
3. 使用真实编码器与解码器完成推拉流压测，确认连续运行期间 `src_dropped == 0`、`dst_dropped == 0`、`app.send_err_pkts == 0`、`app.queue_drop_pkts == 0` 且视频帧率稳定。
4. 验证故障隔离：断开拉流端时确认推流端码率不受影响且出站独立归零；恢复拉流端后自动续传。
5. 如部署主备双 VPS，验证两台节点位于不同机房/线路并在控制台完成集群 Token 聚合。
