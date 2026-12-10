# Haivision 与 SRT-CAM 统计字段对照

资料版本为 [Makito X4 Encoder 1.5 Output Statistics](https://doc.haivision.com/MakitoX4Enc/1.5/output-statistics)、[Makito X4 Decoder 1.6 Stream Statistics](https://doc.haivision.com/MakitoX4Dec/1.6/stream-statistics)、[SRT 1.5.4 Statistics](https://doc.haivision.com/SRT/1.5.4/statistics)、[SRT 1.5.3 Bandwidth Used](https://doc.haivision.com/SRT/1.5.3/bandwidth-used) 和 [libsrt v1.5.4 API statistics](https://github.com/Haivision/srt/blob/v1.5.4/docs/API/statistics.md)。Makito 的流级、SRT 层和解码层统计各有各的观测点。下表的 Input 和 Output 均以 VPS 为参照。

## SRT Input / SRT Output

| 工作台字段 | API / libsrt v1.5.4 | Makito 参考名 | 单位与范围 | 语义和应看变化 |
| --- | --- | --- | --- | --- |
| Input / Output State | `src_connected` / `dst_connected`、方向码率和采集状态 | State | Current | 会话与媒体活动独立。连接无流量显示 Connected。统计过期时待确认。Bonding 同样适用。 |
| Source / Destination Address | `src_peer_ip` / `dst_peer_ip`，本机 socket 对端 | Source Address / Peer Endpoint | Current | 只代表当前所见对端。Bonding 的独立地址见成员。 |
| Input / Output Bitrate | `src_mbps` / `dst_mbps`；普通 SRT 的 `mbpsRecvRate` / `mbpsSendRate`，Bonding 使用可用逻辑码率 | Bitrate / Receive Rate / Send Rate | Mb/s · Current | 与预期节目码率和同一时间段两侧趋势比较。物理成员速率之和不代表唯一媒体。 |
| Video Frame Rate | `video_fps`；本机媒体探测 | 无同义解码 KPI | fps · Current | 当前 VPS 可观测到的媒体帧率估算。Makito 视频输出帧率和 Corrupted Frames 来自具体解码器。 |
| RTT | `src_rtt_ms` / `dst_rtt_ms` · `msRTT` | RTT | ms · Current | 一段 SRT 会话往返时延。观察变化并结合重传和弃包，单次高 RTT 不断定线路故障。Bonding 的方向汇总可能是成员观测汇总。 |
| Latency | `src_tsbpd_ms` / `dst_tsbpd_ms` · `msRcvTsbPdDelay` / `msSndTsbPdDelay` | Latency | ms · Current | 单连接协商后的方向缓冲延迟。缺失或不可确认时 N/A。Bonding 使用成员 RTT 和组统计，单连接延迟栏显示 N/A。 |
| Receive / Send Buffer | `src_buf_ms` / `dst_buf_ms` · `msRcvBuf` / `msSndBuf` | Local Buffer Level | ms · Current | 以时间表示的接收/发送缓冲。接收与发送定义不同。与 Socket Buffer 容量、应用队列占用和端到端延迟分开。Bonding 单连接值 N/A。 |
| Received / Sent Packets | `src_protocol_packets` / `dst_protocol_packets`，可区分口径时取单连接协议计数；兼容历史 `src_packets` / `dst_packets` | Received / Sent Packets | 包 · Selected Range | SRT 层观测。旧版只保留可确认计数。发送侧仅指本机。Bonding 唯一媒体量独立展示。 |
| Received / Sent Unique Bytes | `src_bytes` / `dst_bytes` · `byteRecvUniqueTotal` / `byteSentUniqueTotal` 的方向增量 | Received / Sent Bytes | B、KB、MB、GB · Selected Range | 1 KB = 1,000 B。协议计数与应用消息字节、TS 字节另计。混合 Bonding 口径不强行相加。 |
| Input / Output Lost Packets | `src_lost` / `dst_lost` · `pktRcvLossTotal` / `pktSndLossTotal` | Decoder Lost Packets；发送端参考丢失反馈 | 包 · Selected Range | 接收侧检测缺失，发送侧是本机发送窗口的丢失统计。需结合重传和最终弃包。 |
| Retransmitted Packets (RX) | `src_retrans` · `pktRcvRetrans` | 参考 SRT 接收侧重传统计 | 包 · Selected Range | 引擎累计每次采样的接收重传增量。本机收到的重传包不能直接当作恢复了一份唯一媒体。 |
| Resent Packets | `dst_retrans` · `pktRetransTotal` | Resent Packets | 包 · Selected Range | 本机重发给接收端。接收端播放需到解码器确认。 |
| Skipped Packets | `src_dropped` · `pktRcvDropTotal` | Skipped Packets | 包 · Selected Range | 本机 SRT 接收最终弃包。与检测缺失和迟到分别计数。 |
| Dropped Packets | `dst_dropped` · `pktSndDropTotal` | Dropped Packets | 包 · Selected Range | 本机 SRT 发送侧弃包。无法据此给出远端弃包计数。 |
| Late Packets | `src_belated` · `pktRcvBelated` 的引擎计数投影 | 接收侧迟到相关统计 | 包 · Selected Range | 迟到计数与最终弃包口径各自独立。 |
| Reconnections | `connection_changes.{source,destination}_reconnect` | Reconnections | 次 · Selected Range | 真实重连增量，首次连接另计。缺少兼容字段时 N/A。 |
| Link / Max Bandwidth | `src_link_bw_mbps` / `dst_max_bw_mbps` · `mbpsBandwidth` / `mbpsMaxBW` | Link Bandwidth / Max Bandwidth | Mb/s · Current | 前者是引擎估计，后者是 libsrt 运行时发送上限。上限不代表公网实际容量。 |

SRT 百分比仅用于同一引擎实例、同一普通 SRT 契约且全部样本可比较的范围。Input 分母为该方向协议接收计数加检测缺失，Output 分母为本机协议发送计数。分母不可靠时保留已知计数并显示 N/A。这是 SRT-CAM 对可比较协议计数的区间比率，与按唯一包计算的官方接收弃包比率、唯一媒体恢复率各用独立口径。

## Relay、TS、Bonding 和技术诊断

| 工作台字段 | API / 实际数据源 | Haivision 参照 | 单位与范围 | 解释 |
| --- | --- | --- | --- | --- |
| Received Messages / Forwarded (Local) / Send Errors | `app_rx_ok_pkts` / `app_sent_pkts` / `app_send_errs`，应用层 SRT 接口 | 无同义项 | 消息 · Selected Range | 发送接口接受不等于远端收流。比率分母为区间期初积压加期间收到的消息。 |
| Queue Drops 与子项 | `app_queue_drops`、`queue_drop_classes.*_pkts` | 无同义项 | 消息 · Selected Range | Waiting、Connected、Unknown-state 与 Unclassified 互斥。下游连接存在不代表在播。总项只计一次。 |
| Reconnect Flush / Shutdown Drops / Pending | `app_reconnect_flush_pkts` / `app_shutdown_drop_pkts` / `relay_interval_bounds.close_pkts` | 无同义项 | 消息 · Selected Range | 清除旧数据、停机丢弃和区间期末积压分列。积压含排队与在途提交。Diagnostics 同时给出字节守恒。 |
| Queue Level / Peak Queue / Forwarding P99 | `queue_depth`、`queue_cap`、`queue_peak`、`engine_latency.ingest_to_egress.p99_ms` | 无同义项 | 消息或 ms · Current / Since Start / Rolling Window | 峰值用启动以来范围，P99 只取该原生滚动窗口。排队与 SRT 调用耗时可在 Diagnostics 进一步分离。Bonding 同样适用。 |
| TS Packets / Continuity Errors / Sync Errors / Transport Errors | `ingest_ts` / `egress_ts` 与对应 `timeline_bucket` 里的 `ts_packets`、`cc_errors`、`sync_errors`、`tei_errors` | 无同义解码项 | MPEG-TS 包或事件 · Selected Range | 本机 TS 解析器可保留部分有效区间的错误。TEI 是包头错误指示，CC 需结合输入/输出比较。 |
| Active PIDs / TS Lock | `ingest_ts.active_pids` / `egress_ts.active_pids`、`has_ts_lock` | PID 可作术语参考 | 数量或状态 · Current | PID 数不等于音视频轨道数。TS Lock 表示格式识别；解码画面需独立确认。 |
| Group State / Mode / Bitrate / Drops | `ingest_bonding` / `egress_bonding` 的 `group_state`、`mode`、`native_group.unique_mbps` 和原生组丢弃增量 | Path Redundancy / Path 标签只作术语参考 | Current / Selected Range | Native Group 与 Makito Path Redundancy 各用自身实现与统计。仅在实际启用时展示；历史组丢弃用区间聚合字段，组内唯一计数与成员独立。 |
| Path State / RTT / Bitrate / Lost / Retrans / Dropped | 对应方向 `members[]` 原生成员遥测 | Path 1 / Path 2 | 当前成员状态及采样 | 成员的 `rtt_valid` 和 `valid` 使用各自口径。成员告警与逻辑组媒体弃包分列。 |
| UDP Receive / Send Errors | `host.udp_in_errors`、`udp_rcvbuf_errors`、`udp_sndbuf_errors` | 无同义项 | 主机采样窗口增量 | VPS 全局信号，需和对应窗口的引擎、队列和服务器日志关联。 |
| Socket Buffer Requested / Effective | `src_buf_req_bytes` / `src_buf_eff_bytes`、`dst_buf_req_bytes` / `dst_buf_eff_bytes`；`buf_capped` | 无同义项 | 字节 · Current | 操作系统套接字容量，与 SRT 缓冲时间不同。 |

SRT-CAM 仅观测本机接收、内部转发和发送。远端接收、解码、Corrupted Frames、SDI 输出以及制作端实际切换需要现场确认。

## 故障观测字段与覆盖

`diagnostic_observations` 是 srt-camd 生成的可选字段。每个键表示独立的本机观测，例如 `input_rtt`、`output_rtt`、`relay_io`、`input_path`、`input_group_drop`，或某一方向的会话中断。它沿用已有关注阈值，与旧版 `fault_code` 并存。成员路径和组级媒体采用不同计数口径。

原始采样的 `first_ts` 和 `last_ts` 相同。历史聚合保留实际首末观测时刻，区间含义为“曾观察到”，不度量持续时长。旧记录的 `timeline_bucket.fault_ts` 只属于其所选故障，事件表的 `start_ts` / `end_ts` 只属于该已记录事件。页面不把聚合桶起点视为故障开始。
